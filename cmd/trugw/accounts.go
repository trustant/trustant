// Copyright 2025-2026 Nuvolaris Inc
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published
// by the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package main

// accounts.go creates accounts, and removes the ones whose OpenServerless user
// was deleted by the operator (spec/373-gateway-registration.md).

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	provisionTimeout = 5 * time.Minute
	// Names OpenServerless may refuse in a row before we give up.
	nameTries = 20
)

var (
	// The app name, and a subset of what OpenServerless accepts as a user.
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9]{5,19}$`)
	// What the provisioning API accepts: an ASCII dot-atom local part.
	emailPattern = regexp.MustCompile(`^[a-z0-9_+-]+(\.[a-z0-9_+-]+)*@[a-z0-9-]+(\.[a-z0-9-]+)*\.[a-z]{2,}$`)
)

// reservedNames would be, or look like, a part of the service:
// <name>.<domain> is a public address.
var reservedNames = map[string]bool{"trustant": true, "trustable": true, "truacp": true, "stream": true, "streamer": true,
	"administrator": true, "support": true, "security": true, "account": true, "accounts": true, "signin": true, "signup": true,
	"activate": true, "openserverless": true, "nuvolaris": true, "whisksystem": true, "apihost": true, "seaweedfs": true,
	"postgres": true, "postgresql": true, "couchdb": true, "milvus": true, "mongodb": true, "registry": true, "traefik": true,
	"system": true, "public": true, "kubernetes": true, "anthropic": true, "claude": true, "chatgpt": true, "openai": true,
	"controller": true, "invoker": true, "default": true}

func validEmail(email string) bool {
	return len(email) <= 254 && strings.IndexByte(email, '@') <= 64 && emailPattern.MatchString(email)
}

// normalEmail is the one form of an address, which is what is stored and
// compared, so that a person has one app: lower case, no "+tag", and for Gmail
// (googlemail.com is the same) no dots before the @.
func normalEmail(email string) string {
	local, domain, ok := strings.Cut(strings.ToLower(strings.TrimSpace(email)), "@")
	if !ok {
		return local
	}
	local, _, _ = strings.Cut(local, "+")
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}
	if domain == "gmail.com" {
		local = strings.ReplaceAll(local, ".", "")
	}
	return local + "@" + domain
}

// emailOwner is the OpenServerless user made for the email, if any.
func emailOwner(users []User, email string) string {
	for _, u := range users {
		if normalEmail(u.Email) == email {
			return u.Name
		}
	}
	return ""
}

// baseName is the user name for an email: the letters and digits before the @,
// 6 to 16 of them.
func baseName(email string) string {
	local, _, _ := strings.Cut(strings.ToLower(email), "@")
	var b strings.Builder
	for _, c := range local {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9' && b.Len() > 0) {
			b.WriteRune(c)
		}
	}
	base := b.String()
	if len(base) > 16 {
		base = base[:16]
	}
	if len(base) < 6 {
		base += "app"
	}
	for len(base) < 6 {
		base += "x"
	}
	return base
}

// freeName is the base name, or the base name with the first free number.
func (g *Gateway) freeName(email string, taken map[string]bool) (string, error) {
	base := baseName(email)
	for i := range 10000 {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s%d", base, i)
		}
		if !reservedNames[name] && !taken[name] && g.store.nameFree(name) {
			return name, nil
		}
	}
	return "", errNameTaken
}

// ---------------------------------------------------------------------------
// Limits
// ---------------------------------------------------------------------------

// limiter counts events per key in a sliding window, in memory.
type limiter struct {
	mu     sync.Mutex
	window time.Duration
	events map[string][]time.Time
}

func newLimiter(window time.Duration) *limiter {
	return &limiter{window: window, events: map[string][]time.Time{}}
}

func (l *limiter) liveLocked(key string, now time.Time) []time.Time {
	ev := l.events[key]
	for len(ev) > 0 && now.Sub(ev[0]) >= l.window {
		ev = ev[1:]
	}
	if len(ev) == 0 {
		delete(l.events, key)
	} else {
		l.events[key] = ev
	}
	return ev
}

// take records an event unless the key is at its limit already.
func (l *limiter) take(key string, max int, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.events) > 10000 { // forget the idle keys
		for k := range l.events {
			l.liveLocked(k, now)
		}
	}
	ev := l.liveLocked(key, now)
	if len(ev) >= max {
		return false
	}
	l.events[key] = append(ev, now)
	return true
}

// clientAddr is the visitor's address, or "" when the proxies hide it. Traefik
// drops what the client sent in X-Forwarded-For and puts the address it sees,
// nginx appends Traefik's: the last public one is the visitor. With Traefik's
// service on externalTrafficPolicy Cluster there is none, and limits per
// address must not apply: they would hit everybody at once.
func clientAddr(r *http.Request) string {
	parts := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		if ip.To4() == nil { // one household has a whole /64
			return ip.Mask(net.CIDRMask(64, 128)).String()
		}
		return ip.String()
	}
	return ""
}

// ---------------------------------------------------------------------------
// Sign-in: an email, the code mailed to it, then the app
// ---------------------------------------------------------------------------

// Steps of a sign-in, as its page shows them.
const (
	stepCode    = "code" // waiting for the code
	stepAccount = "account"
	stepApp     = "app"
	stepDone    = "done"
	stepFailed  = "failed"
)

const (
	loginTTL  = time.Hour
	mailedTTL = 15 * time.Minute // life of a mailed code
	codeTries = 5
)

// login is a sign-in in progress, known to its page by a random id. In memory:
// after a restart the page says to start again.
type login struct {
	email   string
	starter string // for a new app
	code    string // hash; empty once proven
	tries   int
	step    string
	message string // why it failed
	at      time.Time
}

var (
	errExpired     = errors.New("this page has expired: enter your email again")
	errUnavailable = errors.New("the server is not available now: try again in a few minutes")
)

const createFailed = "Your app could not be created. Try again in a few minutes."

// startLogin mails a code to the address as typed; the login is of its normal
// form. No code is sent when the email has no account here but an
// OpenServerless user already has it: one app per email.
func (g *Gateway) startLogin(ctx context.Context, to, starter, addr string) (string, error) {
	to = strings.ToLower(strings.TrimSpace(to))
	email := normalEmail(to)
	if !validEmail(to) || !validEmail(email) {
		return "", errors.New("this email address is not valid")
	}
	if _, ok := g.store.byEmail(email); !ok {
		// A list that fails stops nobody here: register checks again.
		if users, err := g.cluster.Users(ctx); err != nil {
			log.Printf("listing the users: %v", err)
		} else if owner := emailOwner(users, email); owner != "" {
			log.Printf("no code sent: the user %s already has this email", owner)
			return "", errEmailTaken
		}
	}
	code, err := g.sendCode(ctx, to, addr, codeMail)
	if err != nil {
		return "", err
	}
	now := g.now()
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, l := range g.logins {
		if now.Sub(l.at) > loginTTL {
			delete(g.logins, id)
		}
	}
	id := randomToken()
	g.logins[id] = &login{email: email, starter: starter, code: hashToken(id + code), step: stepCode, at: now}
	return id, nil
}

// tooMany is the error of a limit.
type tooMany string

func (e tooMany) Error() string { return string(e) }

// sendCode mails a new code, within the limits.
func (g *Gateway) sendCode(ctx context.Context, to, addr string, mail func(cfg Config, to, code string) Mail) (string, error) {
	now := g.now()
	if addr != "" && !g.mails.take("addr "+addr, 10, now) {
		return "", tooMany("too many codes sent to your network: try again in an hour")
	}
	if !g.mails.take("to "+normalEmail(to), 5, now) {
		return "", tooMany("we already sent you several codes: look in the spam folder, or try again in an hour")
	}
	if !g.mails.take("all", 200, now) {
		return "", tooMany("too many people are connecting now: try again in an hour")
	}
	code := randomCode()
	if err := g.mail.Send(ctx, mail(g.cfg, to, code)); err != nil {
		log.Printf("a code was not sent: %v", err)
		return "", errors.New("the email could not be sent: try again in a few minutes")
	}
	return code, nil
}

// onlyDigits drops what people put around and inside a code.
func onlyDigits(code string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, code)
}

// randomCode is 6 digits, each one as likely.
func randomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		panic(err) // crypto/rand never fails
	}
	return fmt.Sprintf("%06d", n)
}

// proveLogin checks the code and starts the creation of the app, unless there
// is one. Called again on a proven login it tries a failed creation again.
func (g *Gateway) proveLogin(id, code, addr string) error {
	code = onlyDigits(code)
	g.mu.Lock()
	l := g.logins[id]
	if l == nil || g.now().Sub(l.at) > loginTTL {
		g.mu.Unlock()
		return errExpired
	}
	if l.code != "" {
		if g.now().Sub(l.at) > mailedTTL || l.tries >= codeTries {
			g.mu.Unlock()
			return errors.New("this code is not valid any more: ask for a new one")
		}
		if l.tries++; subtle.ConstantTimeCompare([]byte(hashToken(id+code)), []byte(l.code)) != 1 {
			g.mu.Unlock()
			return errors.New("the code is wrong: check the last email we sent you")
		}
		l.code = ""
	} else if l.step != stepFailed && l.step != stepCode {
		g.mu.Unlock()
		return nil // already going on
	}
	email, starter := l.email, l.starter
	l.step, l.message = stepAccount, ""
	g.mu.Unlock()
	if err := g.register(email, starter, addr); err != nil {
		g.setStep(id, stepCode) // proven: the next try needs no code
		return err
	}
	return nil
}

func (g *Gateway) setStep(id, step string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if l := g.logins[id]; l != nil {
		l.step = step
	}
}

// progress moves every proven login of this email that waits for its app.
func (g *Gateway) progress(email, step, message string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, l := range g.logins {
		if l.email == email && (l.step == stepAccount || l.step == stepApp) {
			l.step, l.message = step, message
		}
	}
}

func (g *Gateway) loginStatus(id string) (step, message string) {
	g.mu.Lock()
	l := g.logins[id]
	if l == nil {
		g.mu.Unlock()
		return stepFailed, sentence(errExpired)
	}
	step, message = l.step, l.message
	email, starter := l.email, l.starter
	g.mu.Unlock()
	if step == stepDone {
		if a, ok := g.store.byEmail(email); ok && a.starter() != starter {
			message = "You already have an app, made from " + a.starter() + ": it is the one that opens."
		}
	}
	return step, message
}

// endLogin gives the account of a finished login, once.
func (g *Gateway) endLogin(id string) (Account, bool) {
	g.mu.Lock()
	l := g.logins[id]
	if l == nil || l.code != "" || l.step != stepDone || g.now().Sub(l.at) > loginTTL {
		g.mu.Unlock()
		return Account{}, false
	}
	delete(g.logins, id)
	g.mu.Unlock()
	a, ok := g.store.byEmail(l.email)
	return a, ok && a.State == stateActive
}

// register makes sure that the owner of the email has an app; the login pages
// follow it with progress. An app that is there already keeps its starter.
func (g *Gateway) register(email, starter, addr string) error {
	email = normalEmail(email)
	if a, ok := g.store.byEmail(email); ok {
		g.follow(a)
		return nil
	}
	if g.store.customizing(email) {
		return errCustomizing
	}
	account, taken, err := g.reserve(email, starter, addr, false)
	if errors.Is(err, errEmailTaken) { // the same person, on two pages
		if a, ok := g.store.byEmail(email); ok {
			g.follow(a)
			return nil
		}
	}
	if err != nil {
		return err
	}
	g.background(func() { g.create(account, taken) })
	return nil
}

// reserve makes the account of a new app, still without its user and its pod.
// A customization has its own limits.
func (g *Gateway) reserve(email, starter, addr string, custom bool) (account Account, taken map[string]bool, err error) {
	// Taken names are the users in the cluster. Any user with our name found
	// later is ours, so a failed creation may delete it.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	users, err := g.cluster.Users(ctx)
	if err != nil {
		log.Printf("listing the users: %v", err)
		return account, nil, errUnavailable
	}
	taken = map[string]bool{}
	for _, u := range users {
		taken[u.Name] = true
	}
	// One app per email: a user made for this email that we do not know (the
	// account above would be it) means no second app.
	if owner := emailOwner(users, email); owner != "" {
		log.Printf("registering refused: the user %s already has this email", owner)
		return account, nil, errEmailTaken
	}
	now := g.now()
	if addr != "" && !custom && !g.signups.take("addr "+addr, g.cfg.SignupsPerAddr, now) {
		return account, nil, tooMany("too many apps created from your network: try again in an hour")
	}
	if !custom && !g.signups.take("all", g.cfg.SignupsPerHour, now) {
		return account, nil, tooMany("too many people are registering now: try again in an hour")
	}
	a := &Account{Email: email, Starter: starter, PodToken: randomToken(), State: stateCreating, Created: now, Terms: now, Custom: custom}
	for {
		if a.Name, err = g.freeName(email, taken); err != nil {
			return account, nil, errUnavailable
		}
		if err = g.store.reserve(a, g.cfg.MaxAccounts); !errors.Is(err, errNameTaken) {
			break // else somebody took it in the meantime: the next one
		}
	}
	if errors.Is(err, errEmailTaken) {
		return account, nil, err
	}
	g.noticeFull(errors.Is(err, errFull))
	if errors.Is(err, errFull) {
		return account, nil, err
	}
	if err != nil {
		log.Printf("registering: %v", err)
		return account, nil, errUnavailable
	}
	return *a, taken, nil
}

func (g *Gateway) background(fn func()) {
	g.work.Add(1)
	go func() {
		defer g.work.Done()
		fn()
	}()
}

// follow is a login of an email that has an account: ready, or being created
// for another page. In that case create moves this login too, unless it ended
// just before this login waited for it.
func (g *Gateway) follow(a Account) {
	if a.State == stateCreating {
		if b, ok := g.store.byEmail(a.Email); ok && b.State == stateCreating {
			return
		} else if !ok {
			g.progress(a.Email, stepFailed, createFailed)
			return
		}
	} else if err := g.pods.warm(context.Background(), a.Name); err != nil {
		log.Printf("%s: not started now: %v", a.Name, err) // it starts at the first request
	}
	g.progress(a.Email, stepDone, "")
}

// noticeFull tells the operator, once, that nobody can register any more.
func (g *Gateway) noticeFull(full bool) {
	g.mu.Lock()
	tell := full && !g.full
	g.full = full
	g.mu.Unlock()
	if tell {
		g.background(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			if err := g.mail.Send(ctx, fullNotice(g.cfg)); err != nil {
				log.Printf("notice of a full server not sent: %v", err)
			}
		})
	}
}

// provision makes the user and the pod, stopped, of a reserved account, whose
// name can change. After an error undo is needed.
func (g *Gateway) provision(ctx context.Context, a Account, taken map[string]bool) (Account, error) {
	opsPassword := randomToken()
	err := g.cluster.CreateUser(ctx, a.Name, a.Email, opsPassword)
	for tries := 1; errors.Is(err, errNameTaken) && tries < nameTries; tries++ {
		// Retained by OpenServerless, or taken since: the next number.
		taken[a.Name] = true
		var name string
		if name, err = g.freeName(a.Email, taken); err != nil {
			break
		}
		if err = g.store.rename(a.Name, name); err == nil {
			a.Name = name
			err = g.cluster.CreateUser(ctx, a.Name, a.Email, opsPassword)
		} else if errors.Is(err, errNameTaken) {
			taken[name] = true
		}
	}
	if errors.Is(err, errNameTaken) { // the user of that name is not ours: delete nothing
		log.Printf("no free name for %s", a.Name)
		if err := g.store.drop(a.Name); err != nil {
			log.Printf("%s: %v", a.Name, err)
		}
		return a, err
	}
	if err == nil {
		g.progress(a.Email, stepApp, "")
		err = g.cluster.CreatePod(ctx, a, opsPassword)
	}
	return a, err
}

// undo removes what provision made.
func (g *Gateway) undo(a Account) {
	if err := g.store.setState(a.Name, stateRemoving, stateCreating); err == nil {
		g.remove(a.Name)
	} else if !errors.Is(err, errNoAccount) {
		log.Printf("%s: %v", a.Name, err)
	}
	g.progress(a.Email, stepFailed, createFailed)
}

func (g *Gateway) create(a Account, taken map[string]bool) {
	ctx, cancel := context.WithTimeout(context.Background(), provisionTimeout)
	defer cancel()
	a, err := g.provision(ctx, a, taken)
	if err == nil {
		if release, werr := g.pods.acquire(ctx, a.Name, true); werr != nil {
			log.Printf("%s: not started now: %v", a.Name, werr) // it starts at the first request
		} else {
			release()
		}
		err = g.store.setState(a.Name, stateActive, stateCreating)
	}
	if err != nil {
		log.Printf("creating %s failed: %v", a.Name, err)
		g.undo(a)
		return
	}
	log.Printf("created %s", a.Name)
	g.progress(a.Email, stepDone, "")
	if err := g.mail.Send(ctx, registrationNotice(g.cfg, a)); err != nil {
		log.Printf("registration notice for %s not sent: %v", a.Name, err)
	}
	if err := notify(ctx, g.cfg.NotifyURL, registrationMessage(g.cfg, a)); err != nil {
		log.Printf("registration message for %s not sent: %v", a.Name, err)
	}
}

// ---------------------------------------------------------------------------
// Removal
// ---------------------------------------------------------------------------

// remove deletes what is left of an account in the removing state, then frees
// its name. The cleanup job calls it again until everything worked. One at a
// time: a second one, late, would delete a new user that took the name.
func (g *Gateway) remove(name string) {
	g.removal.Lock()
	defer g.removal.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), provisionTimeout)
	defer cancel()
	a, ok := g.store.account(name)
	if !ok || a.State != stateRemoving {
		return
	}
	err := g.cluster.DeletePod(ctx, name)
	if err == nil {
		g.pods.forget(name)
		err = g.cluster.DeleteUser(ctx, name)
	}
	if err == nil {
		err = g.cluster.CleanUser(ctx, name)
	}
	if err != nil {
		log.Printf("removing %s failed, trying again later: %v", name, err)
		return
	}
	if err := g.store.drop(name); err != nil {
		log.Printf("removing %s: %v", name, err)
		return
	}
	log.Printf("removed %s", name)
}

// cleanup goes on with the removals, and with starting undoes the creations a
// restart left half made.
func (g *Gateway) cleanup(starting bool) {
	for _, a := range g.store.accounts() {
		if a.State == stateCreating && starting {
			if err := g.store.setState(a.Name, stateRemoving, stateCreating); err != nil {
				log.Printf("%s: %v", a.Name, err)
				continue
			}
			a.State = stateRemoving
		}
		if a.State == stateRemoving {
			g.remove(a.Name)
		}
	}
	if err := g.store.prune(); err != nil {
		log.Printf("pruning: %v", err)
	}
}

// forget is the last step of util/delete-user.sh, when everything else of the
// user is gone: nobody gets in any more, and the email and the name are free at
// once. Fine when already done; if something fails cleanup goes on with it.
func (g *Gateway) forget(ctx context.Context, name string) error {
	users, err := g.cluster.Users(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(users, func(u User) bool { return u.Name == name }) {
		return errUserExists
	}
	a, ok := g.store.account(name)
	if !ok {
		return nil
	}
	if a.State == stateCreating && g.custom.stop(a.Email) { // its request ends as failed, and removes the rest
		if _, ok := g.store.account(name); !ok {
			return nil
		}
	}
	if a, ok = g.store.account(name); !ok {
		return nil
	}
	if a.State != stateRemoving {
		if err := g.store.setState(name, stateRemoving, stateActive); err != nil {
			return err
		}
		log.Printf("%s: removed by the operator", name)
	}
	g.remove(name)
	if a, ok := g.store.account(name); ok && a.State == stateRemoving {
		return errors.New("something of the user could not be removed: see the log of the gateway")
	}
	return nil
}

var errUserExists = errors.New("the user still exists")

// localHandler is served on the pod's loopback only, for "trugw forget".
func (g *Gateway) localHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /forget/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := g.forget(r.Context(), r.PathValue("name")); err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

// askForget asks the gateway running at base to forget a user: it holds the
// accounts in memory, so another process must not write them.
func askForget(ctx context.Context, base, name string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/forget/"+name, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
		return fmt.Errorf("forgetting %s: %s", name, strings.TrimSpace(string(b)))
	}
	return nil
}
