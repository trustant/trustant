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

// custom.go is https://<domain>/custom (spec/392-custom-request.md): from an
// email and a description to a customized mobifatt, published, whose address and
// credentials are mailed. Requests are in the store; a worker takes each one
// through its states.

import (
	"bytes"
	"cmp"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	reqCode       = "code"
	reqQueued     = "queued"
	reqAnalysing  = "analysing"
	reqChanging   = "changing"
	reqReviewing  = "reviewing"
	reqCreating   = "creating"
	reqPublishing = "publishing"
	reqDone       = "done"
	reqRefused    = "refused"
	reqFailed     = "failed"
)

// What GET /custom/{id} says, when the request has nothing more precise.
var requestMessages = map[string]string{
	reqCode:       "Enter the code we mailed you.",
	reqQueued:     "Your request is in the queue.",
	reqAnalysing:  "Reading your request.",
	reqChanging:   "Changing the app.",
	reqReviewing:  "Checking the changes.",
	reqCreating:   "Creating the container of your app.",
	reqPublishing: "Publishing your app.",
	reqDone:       "Your app is ready: its address and its credentials are in the email we sent you.",
	reqFailed:     "Your app could not be made. You can send the request again.",
}

const (
	customStarter  = "mobifatt"
	minDescription = 10
	maxDescription = 8000
	requestKept    = 7 * 24 * time.Hour // after its end
	requestWaits   = 3 * 24 * time.Hour // for the AI, at most
	creditRetry    = 15 * time.Minute   // how often a worker looks for credit
	busyRetry      = time.Minute        // no room, or the AI does not answer
	busyTries      = 5                  // of an AI that does not answer
	podStart       = 10 * time.Minute   // a throwaway pod has this much more than the agent
	publishTimeout = 40 * time.Minute   // of the app's container, from its start
	maxContainer   = 48 << 20           // bytes a container may send
	internalAddr   = ":8082"            // only the throwaway pods reach it
)

var (
	errCustomizing = errors.New("the app you asked us to customize is being made: wait for our email")
	errCustomOff   = errors.New("customizations are not available now: try again later")
	errNoPlace     = errors.New("no room for a container now")
	errRemoved     = errors.New("removed by the operator")
)

// Request is one customization. Its id is a secret of who made it: here there
// is only its hash, which is the key in the store.
type Request struct {
	Email       string    `json:"email"`
	To          string    `json:"to"`                    // the address as typed
	Description string    `json:"description,omitempty"` // until the end
	Code        string    `json:"code,omitempty"`        // hash; empty once activated
	Tries       int       `json:"tries,omitempty"`
	State       string    `json:"state"`
	Message     string    `json:"message,omitempty"`
	URL         string    `json:"url,omitempty"`
	Created     time.Time `json:"created"`
	Activated   time.Time `json:"activated,omitzero"`
	Ended       time.Time `json:"ended,omitzero"`
	NotBefore   time.Time `json:"not_before,omitzero"`
	Busy        int       `json:"busy,omitempty"` // times the AI did not answer
	Cost        float64   `json:"cost,omitempty"` // dollars spent, by the runs before a restart too
}

func (r *Request) ended() bool { return !r.Ended.IsZero() }

// working is true from the code to the end.
func (r *Request) working() bool { return !r.Activated.IsZero() && !r.ended() }

func (r *Request) expired(now time.Time) bool {
	if r.Activated.IsZero() {
		return now.Sub(r.Created) > loginTTL
	}
	return r.ended() && now.Sub(r.Ended) > requestKept
}

func (s *state) customizing(email string) bool {
	for _, r := range s.Requests {
		if r.Email == email && r.working() {
			return true
		}
	}
	return false
}

func (st *Store) customizing(email string) (yes bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.s.customizing(email)
}

func (st *Store) request(key string) (Request, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if r := st.s.Requests[key]; r != nil {
		return *r, true
	}
	return Request{}, false
}

func (st *Store) changeRequest(key string, fn func(r *Request)) error {
	return st.update(func(s *state) error {
		r := s.Requests[key]
		if r == nil {
			return errNoRequest
		}
		fn(r)
		return nil
	})
}

var errNoRequest = errors.New("there is no such request")

// customizer is nil when the server has no key for the AI.
type customizer struct {
	g    *Gateway
	llm  *llm
	poll time.Duration // how often containers are looked at

	mu      sync.Mutex
	running map[string]*runningRequest
	paused  time.Time // no credit: nothing starts before
	told    bool      // the operators know that there is no credit
}

type runningRequest struct {
	email string
	stop  context.CancelCauseFunc
	over  chan struct{}
}

func newCustomizer(g *Gateway) *customizer {
	if g.cfg.AIKey == "" {
		log.Print("no ANTHROPIC_API_KEY: customizations are off")
		return nil
	}
	if !slices.Contains(g.cfg.Starters, customStarter) {
		log.Printf("%s is not one of the starters: customizations are off", customStarter)
		return nil
	}
	l, err := newLLM(g.cfg.AIKey, g.cfg.AIModel, g.cfg.AIURL)
	if err != nil {
		log.Printf("customizations are off: %v", err)
		return nil
	}
	return &customizer{g: g, llm: l, poll: 2 * time.Second, running: map[string]*runningRequest{}}
}

// ---------------------------------------------------------------------------
// The three calls
// ---------------------------------------------------------------------------

func customError(w http.ResponseWriter, err error) {
	status := http.StatusServiceUnavailable
	var many tooMany
	switch {
	case errors.Is(err, errEmailTaken), errors.Is(err, errCustomizing):
		status = http.StatusConflict
	case errors.As(err, &many):
		status = http.StatusTooManyRequests
	}
	writeJSON(w, status, map[string]string{"error": sentence(err)})
}

func badRequest(w http.ResponseWriter, message string) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": message})
}

func (r *Request) answer(id string) map[string]string {
	out := map[string]string{"id": id, "state": r.State, "message": cmp.Or(r.Message, requestMessages[r.State])}
	if r.URL != "" {
		out["url"] = r.URL
	}
	return out
}

// customFree tells whether the email may have a customization. The users of
// OpenServerless decide; leftover is an account here whose user is gone.
func (g *Gateway) customFree(ctx context.Context, email string) (leftover string, err error) {
	users, err := g.cluster.Users(ctx)
	if err != nil {
		log.Printf("listing the users: %v", err)
		return "", errUnavailable
	}
	if emailOwner(users, email) != "" {
		return "", errEmailTaken
	}
	a, ok := g.store.byEmail(email)
	if ok && a.State == stateCreating {
		return "", errEmailTaken
	}
	return a.Name, nil
}

// customTries is how many times Pi works on a request, the first included.
const customTries = 3

// customRoom is the limit of an hour, and the one of the accounts.
func (g *Gateway) customRoom() error {
	recent := 0
	g.store.mu.Lock()
	for _, r := range g.store.s.Requests {
		if !r.Activated.IsZero() && g.now().Sub(r.Activated) < time.Hour {
			recent++
		}
	}
	g.store.mu.Unlock()
	if recent >= g.cfg.CustomPerHour {
		return tooMany("ci sono state troppe richieste, per favore riprova tra un'ora") // the page is in Italian
	}
	live := 0
	for _, a := range g.store.accounts() {
		if a.State != stateRemoving {
			live++
		}
	}
	if live >= g.cfg.MaxAccounts {
		g.noticeFull(true)
		return errFull
	}
	return nil
}

func (g *Gateway) handleCustom(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email, Description string
		AcceptTerms        bool `json:"accept_terms"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
		badRequest(w, "The request could not be read.")
		return
	}
	to := strings.ToLower(strings.TrimSpace(in.Email))
	email := normalEmail(to)
	description := strings.TrimSpace(in.Description)
	switch n := utf8.RuneCountInString(description); {
	case !validEmail(to) || !validEmail(email):
		badRequest(w, "This email address is not valid.")
		return
	case n < minDescription || n > maxDescription:
		badRequest(w, fmt.Sprintf("The description must have %d to %d characters.", minDescription, maxDescription))
		return
	case !in.AcceptTerms:
		badRequest(w, "The terms of use and the privacy policy must be accepted.")
		return
	case holdsSecret(description):
		badRequest(w, "The description seems to hold a password or a key: take it out.")
		return
	}
	if !g.custom.available() {
		customError(w, errCustomOff)
		return
	}
	_, err := g.customFree(r.Context(), email)
	if err == nil && g.store.customizing(email) {
		err = errCustomizing
	}
	if err == nil {
		err = g.customRoom()
	}
	var code string
	if err == nil {
		code, err = g.sendCode(r.Context(), to, clientAddr(r), customCodeMail)
	}
	if err != nil {
		customError(w, err)
		return
	}
	id := randomToken()
	req := &Request{Email: email, To: to, Description: description, Code: hashToken(id + code), State: reqCode, Created: g.now()}
	if err := g.store.update(func(s *state) error { s.Requests[hashToken(id)] = req; return nil }); err != nil {
		log.Printf("a request was not stored: %v", err)
		customError(w, errUnavailable)
		return
	}
	told := *req
	g.work.Go(func() {
		g.custom.chat(told, "requested")
		g.custom.mail(customArrived(g.cfg, told), hashToken(id))
	})
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id, "state": reqCode})
}

func (g *Gateway) handleActivate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	key := hashToken(id)
	var in struct{ Code string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil || len(onlyDigits(in.Code)) != 6 {
		badRequest(w, "The code has 6 digits.")
		return
	}
	refused := ""
	err := g.store.update(func(s *state) error {
		req := s.Requests[key]
		switch {
		case req == nil || req.expired(g.now()):
			return errNoRequest
		case req.Code == "": // proven already
		case g.now().Sub(req.Created) > mailedTTL || req.Tries >= codeTries:
			refused = "This code is not valid any more: send the request again."
		default:
			req.Tries++
			if subtle.ConstantTimeCompare([]byte(hashToken(id+onlyDigits(in.Code))), []byte(req.Code)) != 1 {
				refused = "The code is wrong: check the last email we sent you."
			}
		}
		return nil
	})
	if errors.Is(err, errNoRequest) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": sentence(err)})
		return
	}
	if err != nil {
		customError(w, errUnavailable)
		return
	}
	if refused != "" {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": refused})
		return
	}
	req, _ := g.store.request(key)
	if req.Code != "" {
		if g.custom == nil {
			customError(w, errCustomOff)
			return
		}
		if _, err = g.customFree(r.Context(), req.Email); err == nil {
			err = g.customRoom()
		}
		if err == nil {
			err = g.store.update(func(s *state) error {
				if s.customizing(req.Email) {
					return errCustomizing
				}
				r := s.Requests[key]
				r.Code, r.State, r.Activated = "", reqQueued, g.now()
				return nil
			})
		}
		if err != nil {
			customError(w, err)
			return
		}
		g.custom.start()
		req.State = reqQueued
	}
	writeJSON(w, http.StatusAccepted, map[string]string{"id": id, "state": req.State})
}

func (g *Gateway) handleCustomState(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	req, ok := g.store.request(hashToken(id))
	if !ok || req.expired(g.now()) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": sentence(errNoRequest)})
		return
	}
	writeJSON(w, http.StatusOK, req.answer(id))
}

// ---------------------------------------------------------------------------
// The queue
// ---------------------------------------------------------------------------

func (c *customizer) available() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.told
}

// resume puts back in the queue what a restart interrupted. The accounts half
// made are removed by cleanup, which comes before.
func (c *customizer) resume(ctx context.Context) {
	if c == nil {
		return
	}
	names, err := c.g.cluster.Throwaways(ctx)
	if err != nil {
		log.Printf("listing the throwaway containers: %v", err)
	}
	for _, name := range names {
		if err := c.g.cluster.DeleteThrowaway(ctx, name); err != nil {
			log.Printf("throwaway container %s: %v", name, err)
		}
	}
	err = c.g.store.update(func(s *state) error {
		for _, r := range s.Requests {
			if r.working() {
				r.State = reqQueued
			}
		}
		return nil
	})
	if err != nil {
		log.Printf("the queue: %v", err)
	}
	c.start()
}

// start takes requests from the queue, oldest first, while there is a free
// place. Called when one arrives or ends, and every minute.
func (c *customizer) start() {
	if c == nil {
		return
	}
	now := c.g.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.paused) {
		return
	}
	places := c.g.cfg.CustomJobs - len(c.running)
	if c.told { // one alone sees whether there is credit again
		places = 1 - len(c.running)
	}
	type waiting struct {
		key string
		Request
	}
	var queue []waiting
	c.g.store.mu.Lock()
	for key, r := range c.g.store.s.Requests {
		if r.State == reqQueued && c.running[key] == nil && !now.Before(r.NotBefore) {
			queue = append(queue, waiting{key, *r})
		}
	}
	c.g.store.mu.Unlock()
	slices.SortFunc(queue, func(a, b waiting) int { return a.Activated.Compare(b.Activated) })
	for _, w := range queue[:max(0, min(places, len(queue)))] {
		ctx, stop := context.WithCancelCause(context.Background())
		run := &runningRequest{email: w.Email, stop: stop, over: make(chan struct{})}
		c.running[w.key] = run
		c.g.background(func() {
			c.run(ctx, stop, w.key, w.Request)
			stop(nil)
			c.mu.Lock()
			delete(c.running, w.key)
			c.mu.Unlock()
			close(run.over)
			c.start()
		})
	}
}

// stop ends the request of an email that is going on, and waits for its end.
func (c *customizer) stop(email string) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	var run *runningRequest
	for _, r := range c.running {
		if r.email == email {
			run = r
		}
	}
	c.mu.Unlock()
	if run == nil {
		return false
	}
	run.stop(errRemoved)
	<-run.over
	return true
}

// run does a request, and decides what its error means.
func (c *customizer) run(ctx context.Context, stop context.CancelCauseFunc, key string, r Request) {
	ctx, cancel := context.WithTimeoutCause(ctx, customTries*(c.g.cfg.CustomTimeout+podStart)+publishTimeout+time.Hour, errors.New("it took too long"))
	defer cancel()
	j := &llmJob{ctx: ctx, cancel: stop, max: c.g.cfg.CustomMaxCost, cost: r.Cost,
		save: func(cost float64) { c.change(key, func(r *Request) { r.Cost = cost }) }}
	made, err := c.work(ctx, j, key, r)
	// What stopped the work says more than the error it caused.
	if cause := context.Cause(ctx); err != nil && cause != nil {
		err = cause
	}
	log.Printf("customization %s: %s, error: %v", key[:8], j.bill(), err)
	c.credit(!errors.Is(err, errNoCredit), j.spent() > r.Cost)

	again := time.Time{}
	switch now := c.g.now(); {
	case err == nil || now.Sub(r.Activated) > requestWaits:
	case errors.Is(err, errNoCredit):
		again = now // the whole queue waits
	case errors.Is(err, errNoPlace), errors.Is(err, errUnavailable):
		again = now.Add(busyRetry)
	case errors.Is(err, errAIBusy) && r.Busy < busyTries:
		again = now.Add(busyRetry)
		c.change(key, func(r *Request) { r.Busy++ })
	}
	if !again.IsZero() {
		c.change(key, func(r *Request) { r.State, r.NotBefore = reqQueued, again })
		return
	}

	// Mails first: a restart in between does the work again, and loses nothing.
	var refused refusedError
	mails := []Mail{}
	end, outcome := func(r *Request) { r.State = reqFailed }, "failed"
	switch {
	case err == nil:
		m := customDoneMail(c.g.cfg, r, made)
		mails = append(mails, m)
		if to := c.g.cfg.CustomCopy; to != "" {
			m.To, m.Subject = to, m.Subject+" ("+r.To+")"
			mails = append(mails, m)
		}
		end, outcome = func(r *Request) { r.State, r.URL = reqDone, c.g.cfg.appURL(made.account.Name) }, "made "+made.account.Name
	case errors.As(err, &refused):
		mails = append(mails, customRefusedMail(c.g.cfg, r, refused.reason))
		end, outcome = func(r *Request) { r.State, r.Message = reqRefused, refused.reason }, "refused"
	default:
		mails = append(mails, customFailedMail(c.g.cfg, r))
	}
	mails = append(mails, customNotice(c.g.cfg, r, made.account, j.bill(), err))
	for _, m := range mails {
		c.mail(m, key)
	}
	// The account and the request end together: a restart finds both or none.
	if serr := c.g.store.update(func(s *state) error {
		if a := s.Accounts[made.account.Name]; err == nil && a != nil {
			a.State = stateActive
		}
		if r := s.Requests[key]; r != nil {
			end(r)
			r.Ended, r.Description = c.g.now(), ""
		}
		return nil
	}); serr != nil {
		log.Printf("customization %s: %v", key[:8], serr)
	}
	cost := fmt.Sprintf("$%.4f", j.spent()) // of all its runs
	log.Printf("customization COST %s: %s, %s", key[:8], cost, outcome)
	switch {
	case err == nil:
		c.release(made, cost) // tells the chat too
	case refused.reason != "":
		c.chat(r, "refused\nCost: "+cost)
	default:
		c.chat(r, "failed\nCost: "+cost)
	}
}

func (c *customizer) change(key string, fn func(r *Request)) {
	if err := c.g.store.changeRequest(key, fn); err != nil {
		log.Printf("customization %s: %v", key[:8], err)
	}
}

// chat tells the operators' chat about a request. The description and the
// reason are in the mails only.
func (c *customizer) chat(r Request, outcome string) {
	text := fmt.Sprintf("Trustant customization: %s\nEmail: %s\nHost: %s\nThe details are in the mail to %s", outcome, r.To, c.g.cfg.Domain, c.g.cfg.MailNotify)
	if err := notify(context.Background(), c.g.cfg.NotifyURL, text); err != nil {
		log.Printf("chat message about a customization not sent: %v", err)
	}
}

// mail tries more than once: nobody has the password but this mail.
func (c *customizer) mail(m Mail, key string) {
	for i := range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		err := c.g.mail.Send(ctx, m)
		cancel()
		if err == nil {
			return
		}
		log.Printf("customization %s: a mail was not sent: %v", key[:8], err)
		if i < 2 {
			time.Sleep(c.poll * 5)
		}
	}
}

// credit pauses the queue when the AI has no credit, and tells the operators
// once; an answer of the AI ends it.
func (c *customizer) credit(ok, answered bool) {
	c.mu.Lock()
	tell := !ok && !c.told
	if !ok {
		c.told, c.paused = true, c.g.now().Add(creditRetry)
	} else if answered {
		c.told, c.paused = false, time.Time{}
	}
	c.mu.Unlock()
	if !tell {
		return
	}
	c.g.background(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		m := noCreditNotice(c.g.cfg)
		if err := c.g.mail.Send(ctx, m); err != nil {
			log.Printf("notice of no credit not sent: %v", err)
		}
		if err := notify(ctx, c.g.cfg.NotifyURL, m.Text); err != nil {
			log.Printf("message of no credit not sent: %v", err)
		}
	})
}

// ---------------------------------------------------------------------------
// The work
// ---------------------------------------------------------------------------

// customApp is a finished customization.
type customApp struct {
	account            Account
	username, password string
	summary            string
	hold               func() // lets its container go
}

func (c *customizer) work(ctx context.Context, j *llmJob, key string, r Request) (made customApp, err error) {
	state := func(s string) { c.change(key, func(r *Request) { r.State = s }) }
	state(reqAnalysing)
	if err := c.llm.analyse(ctx, j, r.Description); err != nil {
		return made, err
	}
	if !c.g.pods.takePlace() {
		return made, errNoPlace
	}
	placed := true
	leave := func() {
		if placed {
			placed = false
			c.g.pods.givePlace()
		}
	}
	defer leave()

	var done *containerResult
	var base *appFiles
	var problems []string
	for try := range customTries {
		state(reqChanging)
		work := containerWork{Starter: customStarter, Model: c.llm.model, Seconds: int(c.g.cfg.CustomTimeout.Seconds()), Prompt: agentPrompt(r.Description, problems)}
		if done != nil {
			work.Files = done.Files
		}
		if base, done, err = c.throwaway(ctx, j, fmt.Sprintf("%s-%d", key[:12], try), work); err != nil {
			return made, err
		}
		state(reqReviewing)
		if problems, err = c.llm.review(ctx, j, r.Description, base.Files, done.Files); err != nil {
			return made, err
		}
		if done.Error != "" {
			problems = append(problems, done.Error)
		}
		if len(problems) == 0 {
			break
		}
		log.Printf("customization %s: the review found %d problems: %s", key[:8], len(problems), oneLine(strings.Join(problems, "; "), 1500))
	}
	if len(problems) > 0 {
		return made, reviewError{problems}
	}
	made.summary = oneLine(done.Summary, 1500)

	state(reqCreating)
	leftover, err := c.g.customFree(ctx, r.Email)
	if err != nil {
		return made, err
	}
	if leftover != "" { // its user was deleted: nothing of it must be left
		if err := c.g.forget(ctx, leftover); err != nil {
			return made, err
		}
	}
	a, taken, err := c.g.reserve(r.Email, customStarter, "", true)
	if err != nil {
		return made, err
	}
	defer func() {
		if err != nil {
			if made.hold != nil {
				made.hold()
			}
			c.g.undo(a)
		}
	}()
	provision, cancel := context.WithTimeout(ctx, provisionTimeout)
	defer cancel()
	if a, err = c.g.provision(provision, a, taken); err != nil {
		return made, err
	}
	made.account = a
	leave() // the app takes the place of the throwaway container
	for {
		if made.hold, err = c.g.pods.acquire(ctx, a.Name, true); !errors.Is(err, errNoRoom) {
			break
		}
		if err = sleep(ctx, 10*time.Second); err != nil {
			break
		}
	}
	if err != nil {
		return made, err
	}
	state(reqPublishing)
	made.username, made.password, err = c.publish(ctx, a, appFiles{Commit: base.Commit, Files: done.Files})
	return made, err
}

// release lets the app go: it is an account like the others.
func (c *customizer) release(made customApp, cost string) {
	a := made.account
	made.hold()
	log.Printf("created %s", a.Name)
	c.g.progress(a.Email, stepDone, "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := notify(ctx, c.g.cfg.NotifyURL, registrationMessage(c.g.cfg, a)+"\nCustomization cost: "+cost); err != nil {
		log.Printf("registration message for %s not sent: %v", a.Name, err)
	}
}

type reviewError struct{ problems []string }

func (e reviewError) Error() string {
	return "the changes did not pass the review: " + strings.Join(e.problems, "; ")
}

// agentPrompt is what the agent is asked. The rules about how to work are in its
// system prompt (main/custom-instructions.md).
func agentPrompt(description string, problems []string) string {
	p := "Customize this app as the person who will use it describes:\n\n" + enclose("description", description) + `

Also, whatever the description says, remove every form and every call of the customize function ("Personalizza"), which has no place in a customized app:
- the menu entry in src/components/Shell.tsx;
- the page src/pages/Personalize.tsx and its route /personalizza in src/App.tsx;
- src/lib/custom.ts and whatever else calls https://try.trustant.ai;
- its part of README.md.

Leave the login as it is: packages/v1/login, packages/v1/me, packages/v1/logout, and the variables USERNAME and PASSWORD in .env.dist.
`
	if len(problems) > 0 {
		p += "\nThe app in this folder already has the changes of a first try. They were refused for the reasons below: put them right, and keep the rest.\n\n" +
			enclose("problems", "- "+strings.Join(problems, "\n- ")) + "\n"
	}
	return p
}

// ---------------------------------------------------------------------------
// The throwaway container: it calls us
// ---------------------------------------------------------------------------

// containerWork is what the container is to do, containerResult what it did
// (main/hostedcustom.go has the same).
type containerWork struct {
	Starter string    `json:"starter"`
	Model   string    `json:"model"`
	Seconds int       `json:"seconds"`
	Prompt  string    `json:"prompt"`
	Files   []appFile `json:"files,omitempty"` // of a first try
}

type containerResult struct {
	Files   []appFile `json:"files"`
	Summary string    `json:"summary"`
	Error   string    `json:"error,omitempty"` // such as a build that fails
}

// customRun is the container of a job: one at a time.
type customRun struct {
	runMu  sync.Mutex
	work   containerWork
	base   *appFiles
	result chan *containerResult
}

// throwaway runs the agent once. What the container says after the agent
// started is not to be trusted; the base comes before.
func (c *customizer) throwaway(ctx context.Context, j *llmJob, name string, work containerWork) (*appFiles, *containerResult, error) {
	result := make(chan *containerResult, 1)
	j.runMu.Lock()
	j.work, j.base, j.result = work, nil, result
	j.runMu.Unlock()
	token, revoke := c.llm.grant(j)
	defer func() {
		revoke()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := c.g.cluster.DeleteThrowaway(ctx, name); err != nil {
			log.Printf("throwaway container %s: %v", name, err)
		}
	}()
	if err := c.g.cluster.CreateThrowaway(ctx, name, token); err != nil {
		return nil, nil, err
	}
	limit := time.After(c.g.cfg.CustomTimeout + podStart)
	tick := time.NewTicker(c.poll)
	defer tick.Stop()
	ended := false
	for {
		select {
		case r := <-result:
			j.runMu.Lock()
			defer j.runMu.Unlock()
			if r == nil || j.base == nil {
				return nil, nil, errors.New("the throwaway container gave no sources")
			}
			return j.base, r, nil
		case <-limit:
			return nil, nil, errors.New("the agent took too long")
		case <-ctx.Done():
			return nil, nil, context.Cause(ctx)
		case <-tick.C:
			if ended { // and nothing came meanwhile
				return nil, nil, errors.New("the throwaway container ended without a result")
			}
			var err error
			if ended, err = c.g.cluster.ThrowawayEnded(ctx, name); err != nil {
				log.Printf("throwaway container %s: %v", name, err)
			}
		}
	}
}

// internalHandler is on a port that only the throwaway containers reach.
func (c *customizer) internalHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", c.llm.handleMessages)
	mux.HandleFunc("GET /", c.llm.handleNPM)
	with := func(fn func(w http.ResponseWriter, r *http.Request, j *llmJob)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			j := c.llm.job(r)
			if j == nil {
				http.Error(w, "this token is not valid", http.StatusUnauthorized)
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, maxContainer)
			fn(w, r, j)
		}
	}
	mux.HandleFunc("GET /trustant/work", with(func(w http.ResponseWriter, r *http.Request, j *llmJob) {
		j.runMu.Lock()
		defer j.runMu.Unlock()
		writeJSON(w, http.StatusOK, j.work)
	}))
	mux.HandleFunc("POST /trustant/base", with(func(w http.ResponseWriter, r *http.Request, j *llmJob) {
		var base appFiles
		if err := json.NewDecoder(r.Body).Decode(&base); err != nil || len(base.Files) == 0 {
			http.Error(w, "the files could not be read", http.StatusBadRequest)
			return
		}
		j.runMu.Lock()
		defer j.runMu.Unlock()
		if j.base != nil { // the agent may be at work
			http.Error(w, "already sent", http.StatusConflict)
			return
		}
		j.base = &base
		w.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /trustant/result", with(func(w http.ResponseWriter, r *http.Request, j *llmJob) {
		var result containerResult
		if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
			http.Error(w, "the result could not be read", http.StatusBadRequest)
			return
		}
		j.runMu.Lock()
		defer j.runMu.Unlock()
		select {
		case j.result <- &result:
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "already sent", http.StatusConflict)
		}
	}))
	return mux
}

// ---------------------------------------------------------------------------
// The container of the app: we call it
// ---------------------------------------------------------------------------

// publish gives the reviewed files to the app's container, which makes the
// credentials, publishes and tries the login.
func (c *customizer) publish(ctx context.Context, a Account, files appFiles) (username, password string, err error) {
	ctx, cancel := context.WithTimeoutCause(ctx, publishTimeout, errors.New("publishing took too long"))
	defer cancel()
	call := func(method string, body, out any) error {
		data, err := json.Marshal(body)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.g.cluster.PodURL(a.Name)+"/custom", bytes.NewReader(data))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+a.PodToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		data, err = io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err != nil {
			return err
		}
		if resp.StatusCode >= 300 {
			return fmt.Errorf("the app's container: HTTP %d %s", resp.StatusCode, oneLine(string(data), 300))
		}
		return json.Unmarshal(data, out)
	}
	var st struct{ State, Error, Username, Password string }
	if err := call(http.MethodPost, files, &st); err != nil {
		return "", "", err
	}
	for lost := 0; ; {
		switch st.State {
		case "done":
			if st.Username == "" || st.Password == "" {
				return "", "", errors.New("the app's container gave no credentials")
			}
			return st.Username, st.Password, nil
		case "failed":
			return "", "", errors.New("publishing: " + st.Error)
		}
		if err := sleep(ctx, c.poll); err != nil {
			return "", "", context.Cause(ctx)
		}
		if err := call(http.MethodGet, nil, &st); err == nil {
			lost = 0
		} else if lost++; lost > 30 {
			return "", "", err
		}
	}
}
