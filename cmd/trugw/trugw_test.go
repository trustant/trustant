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

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type fakeCluster struct {
	mu       sync.Mutex
	t        *testing.T
	users    map[string]bool
	emails   map[string]string // email by user, as in the WhisksUser
	retained map[string]bool   // refused by the provisioning API with 409
	pods     map[string]*httptest.Server
	tokens   map[string]string // pod token by user
	scale    map[string]int
	starts   int
	failPod  bool
	failDel  int // deletions that fail before one works
	failList bool
	cleaned  []string
	custom   http.HandlerFunc         // /custom of a pod, behind its token
	agent    func(name, token string) // what a throwaway pod does
	throws   map[string]bool          // the throwaway pods there are
}

func newFakeCluster(t *testing.T) *fakeCluster {
	return &fakeCluster{t: t, users: map[string]bool{}, emails: map[string]string{}, retained: map[string]bool{}, pods: map[string]*httptest.Server{},
		tokens: map[string]string{}, scale: map[string]int{}}
}

func (f *fakeCluster) Users(context.Context) ([]User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failList {
		return nil, errors.New("API down")
	}
	var users []User
	for name := range f.users {
		users = append(users, User{Name: name, Email: f.emails[name]})
	}
	return users, nil
}

func (f *fakeCluster) CleanUser(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users[name] {
		return errors.New("the user still exists")
	}
	delete(f.retained, name)
	f.cleaned = append(f.cleaned, name)
	return nil
}

// kubectlDelete is the operator removing a user by hand.
func (f *fakeCluster) kubectlDelete(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.users, name)
	f.retained[name] = true
}

func (f *fakeCluster) CreateUser(_ context.Context, name, email, password string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.users[name] || f.retained[name] {
		return errNameTaken
	}
	f.users[name], f.emails[name] = true, email
	return nil
}

func (f *fakeCluster) DeleteUser(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failDel > 0 {
		f.failDel--
		return errors.New("cluster down")
	}
	if f.users[name] {
		f.retained[name] = true
	}
	delete(f.users, name)
	return nil
}

func (f *fakeCluster) CreatePod(_ context.Context, a Account, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failPod {
		return errors.New("no disk")
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "pod-" + a.Name, Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "whoami"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: a.Name}}}, nil, nil
	})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	f.tokens[a.Name] = a.PodToken
	f.pods[a.Name] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+a.PodToken || r.Header.Get("Cookie") != "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/custom" && a.Custom {
			f.custom(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	return nil
}

func (f *fakeCluster) DeletePod(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.pods, name)
	delete(f.scale, name)
	return nil
}

func (f *fakeCluster) Scale(_ context.Context, name string, n int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n == 1 {
		f.starts++
	}
	f.scale[name] = n
	return nil
}

func (f *fakeCluster) Ready(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.scale[name] == 1 && f.pods[name] != nil, nil
}

func (f *fakeCluster) Running(context.Context) ([]string, error) { return nil, nil }

func (f *fakeCluster) PodURL(name string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.pods[name]; s != nil {
		return s.URL
	}
	return "http://127.0.0.1:1"
}

func (f *fakeCluster) CreateThrowaway(_ context.Context, name, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.throws == nil {
		f.throws = map[string]bool{}
	}
	f.throws[name] = true
	go f.agent(name, token)
	return nil
}

func (f *fakeCluster) ThrowawayEnded(_ context.Context, name string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.throws[name], nil
}

func (f *fakeCluster) DeleteThrowaway(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.throws, name)
	return nil
}

func (f *fakeCluster) Throwaways(context.Context) (names []string, _ error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for n := range f.throws {
		names = append(names, n)
	}
	return names, nil
}

type fakeMail struct {
	mu   sync.Mutex
	sent []Mail
	fail bool
}

func (f *fakeMail) Send(_ context.Context, m Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return errors.New("mail down")
	}
	f.sent = append(f.sent, m)
	return nil
}

func (f *fakeMail) to(addr string) []Mail {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []Mail
	for _, m := range f.sent {
		if m.To == addr {
			out = append(out, m)
		}
	}
	return out
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	*testing.T
	g       *Gateway
	cluster *fakeCluster
	mail    *fakeMail
	clock   *clock
	srv     *httptest.Server
}

func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{T: t, cluster: newFakeCluster(t), mail: &fakeMail{}, clock: &clock{t: time.Now()}}
	var h http.Handler
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, r) }))
	cfg := Config{Domain: "try.example.com", BaseURL: e.srv.URL, MailNotify: "info@example.com", MailFrom: "noreply@example.com",
		MaxAccounts: 5, MaxPods: 2, SignupsPerAddr: 3, SignupsPerHour: 10, Idle: 30 * time.Minute, Starters: []string{"trureact", "truerp"}}
	store, err := openStore(filepath.Join(t.TempDir(), "state.json"), e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	e.g = newGateway(cfg, store, e.cluster, e.mail, e.clock.now)
	e.g.lookupTXT = func(context.Context, string) ([]string, error) { return nil, errors.New("no DNS in the tests") }
	h = e.g.handler()
	t.Cleanup(func() { e.g.work.Wait(); e.srv.Close() })
	return e
}

func (e *env) get(c *http.Client, url string) (*http.Response, string) {
	e.Helper()
	resp, err := c.Get(url)
	if err != nil {
		e.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func (e *env) post(c *http.Client, path string, form url.Values) (*http.Response, string) {
	e.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", e.srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		e.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

var codeRe = regexp.MustCompile(`code is: (\d{6})\n`)

// code is the last one mailed to that email.
func (e *env) code(email string) string {
	e.Helper()
	mails := e.mail.to(email)
	if len(mails) == 0 {
		e.Fatalf("no mail to %s", email)
	}
	m := codeRe.FindStringSubmatch(mails[len(mails)-1].Text)
	if m == nil {
		e.Fatalf("no code in %q", mails[len(mails)-1].Text)
	}
	return m[1]
}

// proven is a sign-in whose code was entered and whose creation is over.
func (e *env) proven(email string) (id string) {
	e.Helper()
	id, err := e.g.startLogin(context.Background(), email, firstStarter, "")
	if err != nil {
		e.Fatalf("%s: %v", email, err)
	}
	if err := e.g.proveLogin(id, e.code(email), ""); err != nil {
		e.Fatalf("%s: %v", email, err)
	}
	e.g.work.Wait()
	return id
}

func (e *env) register(email string) (step, message string) {
	e.Helper()
	return e.g.loginStatus(e.proven(email))
}

// account makes an account with that name.
func (e *env) account(name string) {
	e.Helper()
	if step, message := e.register(name + "@example.com"); step != stepDone {
		e.Fatalf("%s: %s %s", name, step, message)
	}
	if _, ok := e.g.store.account(name); !ok {
		e.Fatalf("no account %s", name)
	}
}

const (
	callback = "http://localhost:4321/callback"
	verifier = "verifier-0123456789-0123456789-0123456789-012"
)

// browser stops at the redirect to the callback.
func (e *env) browser() *http.Client {
	c := *e.srv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

func (e *env) authForm() url.Values {
	q := authRequest{ClientID: e.g.newClientID([]string{callback}), Redirect: callback, State: "st", Resource: e.srv.URL + "/mcp",
		Challenge: challengeOf(verifier)}
	return q.values()
}

func with(form url.Values, kv ...string) url.Values {
	out := url.Values{}
	for k, v := range form {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out.Set(kv[i], kv[i+1])
	}
	return out
}

type tokens struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Expires int    `json:"expires_in"`
	Error   string `json:"error"`
}

func (e *env) token(form url.Values) (int, tokens) {
	e.Helper()
	resp, body := e.post(e.srv.Client(), "/oauth/token", form)
	var tk tokens
	json.Unmarshal([]byte(body), &tk)
	return resp.StatusCode, tk
}

func (e *env) codeForm(code string) url.Values {
	return url.Values{"grant_type": {"authorization_code"}, "code": {code}, "code_verifier": {verifier},
		"client_id": {e.authForm().Get("client_id")}, "redirect_uri": {callback}}
}

// signin is the whole page for that email: the OAuth code it ends with.
func (e *env) signin(email string) string {
	e.Helper()
	resp, body := e.post(e.browser(), "/connect/confirm", with(e.authForm(), "id", e.proven(email)))
	loc, err := resp.Location()
	if err != nil {
		e.Fatalf("confirm: %d %s", resp.StatusCode, body)
	}
	return loc.Query().Get("code")
}

// tokens of a user, without the page.
func (e *env) tokens(name string) (tk tokens) {
	e.Helper()
	w := httptest.NewRecorder()
	e.g.issueTokens(w, name, e.authForm().Get("client_id"), randomToken(), "")
	if json.Unmarshal(w.Body.Bytes(), &tk); tk.Access == "" {
		e.Fatalf("%s: %s", name, w.Body)
	}
	return tk
}

func (e *env) mcpStatus(name, method, body string) int {
	e.Helper()
	status := e.tokenStatus(e.tokens(name).Access, method, body)
	// The answer can arrive just before the gateway lets the pod go.
	for i := 0; i < 1000; i++ {
		e.g.pods.mu.Lock()
		p := e.g.pods.pods[name]
		busy := p != nil && p.active > 0
		e.g.pods.mu.Unlock()
		if !busy {
			break
		}
		time.Sleep(time.Millisecond)
	}
	return status
}

func (e *env) tokenStatus(access, method, body string) int {
	e.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+access)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		e.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

type addBearer struct {
	http.RoundTripper
	token string
}

func (b addBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	r.Header.Set("Cookie", "x=y")
	return b.RoundTripper.RoundTrip(r)
}

func (e *env) whoami(access string) string {
	e.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: addBearer{e.srv.Client().Transport, access}}}, nil)
	if err != nil {
		e.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "whoami"})
	if err != nil {
		e.Fatal(err)
	}
	return res.Content[0].(*mcp.TextContent).Text
}

const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// TestFullFlow is what Claude does, with the SDK's own client: discovery,
// registration, the page in the browser (email, code, creation, confirmation),
// token, tool call.
func TestFullFlow(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	e := newEnv(t)
	fetch := func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		b := e.browser()
		resp, body := e.get(b, args.URL)
		if resp.StatusCode != 200 || !strings.Contains(body, "Send me the activation code") {
			return nil, fmt.Errorf("authorize: %d %s", resp.StatusCode, body)
		}
		u, _ := url.Parse(args.URL)
		resp, body = e.post(b, "/connect/email", url.Values{"email": {" Maria.Rossi@example.com "}, "terms": {"yes"}, "privacy": {"yes"}})
		var answer struct{ ID string }
		if json.Unmarshal([]byte(body), &answer); answer.ID == "" {
			return nil, fmt.Errorf("email: %d %s", resp.StatusCode, body)
		}
		id := url.Values{"id": {answer.ID}}
		confirm := with(u.Query(), "id", answer.ID)
		e.g.work.Wait()
		if len(e.cluster.users) != 0 || len(e.g.store.accounts()) != 0 {
			return nil, errors.New("nothing may be created before the code")
		}
		if resp, _ := e.post(b, "/connect/confirm", confirm); resp.StatusCode != http.StatusForbidden {
			return nil, fmt.Errorf("confirmed before the code: %d", resp.StatusCode)
		}
		code := e.code("maria.rossi@example.com")
		if resp, body := e.post(b, "/connect/code", with(id, "code", code[:3]+" "+code[3:])); resp.StatusCode != 200 {
			return nil, fmt.Errorf("code: %d %s", resp.StatusCode, body)
		}
		e.g.work.Wait()
		if _, body := e.post(b, "/connect/progress", id); !strings.Contains(body, `"step":"done"`) {
			return nil, errors.New(body)
		}
		resp, body = e.post(b, "/connect/confirm", confirm)
		loc, err := resp.Location()
		if err != nil {
			return nil, fmt.Errorf("confirm: %d %s", resp.StatusCode, body)
		}
		if resp, _ := e.post(b, "/connect/confirm", confirm); resp.StatusCode != http.StatusForbidden {
			return nil, fmt.Errorf("confirmed twice: %d", resp.StatusCode)
		}
		for _, secret := range []string{code, answer.ID, loc.Query().Get("code")} {
			if strings.Contains(logs.String(), secret) {
				return nil, fmt.Errorf("a secret in the logs: %s", logs.String())
			}
		}
		q := loc.Query()
		return &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	}
	handler, err := auth.NewAuthorizationCodeHandler(&auth.AuthorizationCodeHandlerConfig{
		DynamicClientRegistrationConfig: &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "Claude", RedirectURIs: []string{callback}}},
		RedirectURL: callback, AuthorizationCodeFetcher: fetch, Client: e.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: e.srv.Client(), OAuthHandler: handler}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "whoami"})
	if err != nil || res.Content[0].(*mcp.TextContent).Text != "mariarossi" {
		t.Fatalf("%+v %v", res, err)
	}
	if a, _ := e.g.store.account("mariarossi"); a.Terms.IsZero() || a.State != stateActive {
		t.Errorf("%+v", a)
	}
	// The same email again finds the same app.
	if step, _ := e.register("maria.rossi@example.com"); step != stepDone || len(e.g.store.accounts()) != 1 || len(e.cluster.users) != 1 {
		t.Error(step)
	}
}

func TestLoginCodes(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	start := func(email string) (id, code, wrong string) {
		t.Helper()
		id, err := e.g.startLogin(ctx, email, firstStarter, "")
		if err != nil {
			t.Fatal(err)
		}
		code = e.code(email)
		if wrong = "000000"; code == wrong {
			wrong = "000001"
		}
		return id, code, wrong
	}
	id, code, wrong := start("maria1@example.com")
	other, otherCode, _ := start("bobby1@example.com")
	if otherCode != code && e.g.proveLogin(other, code, "") == nil {
		t.Error("the code of another sign-in")
	}
	for range codeTries {
		if e.g.proveLogin(id, wrong, "") == nil {
			t.Fatal("a wrong code")
		}
	}
	if e.g.proveLogin(id, code, "") == nil {
		t.Error("too many tries must end the code")
	}
	id, code, _ = start("maria1@example.com")
	e.clock.add(mailedTTL + time.Second)
	if e.g.proveLogin(id, code, "") == nil {
		t.Error("an old code")
	}
	if err := e.g.proveLogin("nope", code, ""); !errors.Is(err, errExpired) {
		t.Error(err)
	}
	if _, ok := e.g.endLogin(id); ok || len(e.g.store.accounts()) != 0 {
		t.Error("nothing without the code")
	}
	for range 3 {
		start("maria1@example.com")
	}
	if _, err := e.g.startLogin(ctx, "maria1@example.com", firstStarter, ""); err == nil {
		t.Error("the mails to one person must be limited")
	}
	for i := range 11 {
		if _, err := e.g.startLogin(ctx, fmt.Sprintf("x%d@example.com", i), firstStarter, "203.0.113.9"); (err == nil) != (i < 10) {
			t.Errorf("mail %d from one address: %v", i, err)
		}
	}
	e.mail.fail = true
	if _, err := e.g.startLogin(ctx, "new@example.com", firstStarter, ""); err == nil || !strings.Contains(err.Error(), "could not be sent") {
		t.Error(err)
	}
}

func TestFormRules(t *testing.T) {
	e := newEnv(t)
	good := url.Values{"email": {"a@example.com"}, "terms": {"yes"}, "privacy": {"yes"}}
	for name, change := range map[string][2]string{"no terms": {"terms", ""}, "no privacy": {"privacy", ""}, "no email": {"email", ""}, "bad email": {"email", "a@b"}} {
		if resp, body := e.post(e.srv.Client(), "/connect/email", with(good, change[0], change[1])); resp.StatusCode != 400 || !strings.Contains(body, `"error"`) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/connect/email", "/connect/code", "/connect/progress", "/connect/confirm"} {
		for header, value := range map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://maria1.try.example.com"} {
			req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, strings.NewReader(good.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set(header, value)
			resp, err := e.srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", path, header, value, resp.StatusCode)
			}
		}
	}
	if len(e.mail.sent) != 0 {
		t.Error("a refused form must send nothing")
	}
}

func TestMails(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	user, info := e.mail.to("maria1@example.com"), e.mail.to("info@example.com")
	if len(user) != 1 || len(info) != 1 || len(e.mail.sent) != 2 {
		t.Fatalf("%d mails to the user, %d to info, %d in all", len(user), len(info), len(e.mail.sent))
	}
	code := e.code("maria1@example.com")
	for _, want := range []string{code, "Show Trustant app", "build what you want", "for testing only", "never give the code to anybody",
		"free of charge for 30 days", "Build multiple apps on your machine", "Package your apps", "€99/year", "with this same email", "as long as your subscription is active", "illegal purposes", "Buy the Developer Kit subscription", "Use local AI to build apps", devKitURL, e.srv.URL + "/terms"} {
		if !strings.Contains(strings.ToLower(user[0].Text), strings.ToLower(want)) || !strings.Contains(strings.ToLower(user[0].HTML), strings.ToLower(want)) {
			t.Errorf("the mail lacks %q", want)
		}
	}
	if !strings.Contains(user[0].Subject, code) {
		t.Error("the subject has the code")
	}
	for _, want := range []string{"maria1@example.com", "https://maria1.try.example.com", "util/delete-user.sh maria1"} {
		if !strings.Contains(info[0].Text, want) {
			t.Errorf("the notice lacks %q", want)
		}
	}
	if strings.Contains(info[0].Text, code) {
		t.Error("the notice must not have the code")
	}
}

func TestUsersAreIsolated(t *testing.T) {
	e := newEnv(t)
	e.account("alice1")
	e.account("bobby1")
	for _, name := range []string{"alice1", "bobby1"} {
		status, tk := e.token(e.codeForm(e.signin(name + "@example.com")))
		if status != 200 {
			t.Fatal(status, tk)
		}
		if got := e.whoami(tk.Access); got != name {
			t.Errorf("%s reached %s", name, got)
		}
	}
	for _, bad := range []string{"", "nope", e.cluster.tokens["alice1"], e.tokens("alice1").Refresh} {
		if s := e.tokenStatus(bad, http.MethodPost, initialize); s != http.StatusUnauthorized {
			t.Errorf("token %q: %d", bad, s)
		}
	}
}

func TestUnauthorizedPointsToTheMetadata(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.get(e.srv.Client(), e.srv.URL+"/mcp")
	if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+e.srv.URL+`/.well-known/oauth-protected-resource/mcp"`) {
		t.Fatalf("%d %q", resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
	}
}

func TestRedirects(t *testing.T) {
	for raw, want := range map[string]bool{
		"https://claude.ai/api/mcp/auth_callback":               true,
		"https://claude.com/api/mcp/auth_callback":              true,
		"https://chatgpt.com/connector_platform_oauth_redirect": true,
		"https://chatgpt.com/connector/oauth/abc":               true,
		"http://localhost:1234/callback":                        true,
		"http://127.0.0.1/callback":                             true,
		"https://claude.ai/other":                               false,
		"http://claude.ai/api/mcp/auth_callback":                false,
		"https://claude.ai.evil.com/api/mcp/auth_callback":      false,
		"https://claude.ai@evil.com/api/mcp/auth_callback":      false,
		"https://chatgpt.com/connector/oauth/../../x":           false,
		"http://localhost.evil.com/callback":                    false,
		"https://evil.com/callback":                             false,
		"javascript:alert(1)":                                   false,
		"https://claude.ai/api/mcp/auth_callback#x":             false,
		"https://maria1.try.example.com/api/mcp/auth_callback":  false,
	} {
		if got := allowedRedirect(raw); got != want {
			t.Errorf("%s: %v", raw, got)
		}
	}
	reg := []string{"http://localhost:1/callback"}
	if !redirectRegistered(reg, "http://localhost:999/callback") || redirectRegistered(reg, "http://localhost:999/other") ||
		redirectRegistered(reg, "https://claude.ai/api/mcp/auth_callback") {
		t.Error("loopback port matching")
	}
	e := newEnv(t)
	for name, form := range map[string]url.Values{
		"forged client":       with(e.authForm(), "client_id", "WyJodHRwOi8vbG9jYWxob3N0L2NiIl0.xxxx"),
		"unregistered target": with(e.authForm(), "redirect_uri", "https://claude.ai/api/mcp/auth_callback"),
		"evil target":         with(e.authForm(), "redirect_uri", "https://evil.com/"),
	} {
		if resp, _ := e.get(e.browser(), e.srv.URL+"/oauth/authorize?"+form.Encode()); resp.StatusCode != 400 {
			t.Errorf("%s: %d, must show an error and never redirect", name, resp.StatusCode)
		}
	}
	for name, form := range map[string]url.Values{
		"no PKCE":        with(e.authForm(), "code_challenge", ""),
		"plain PKCE":     with(e.authForm(), "code_challenge_method", "plain"),
		"other resource": with(e.authForm(), "resource", "https://evil.com/mcp"),
	} {
		resp, _ := e.get(e.browser(), e.srv.URL+"/oauth/authorize?"+form.Encode())
		if loc, err := resp.Location(); err != nil || loc.Query().Get("error") == "" || loc.Query().Get("code") != "" {
			t.Errorf("%s: %d %v", name, resp.StatusCode, loc)
		}
	}
}

func TestCodeRules(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	code := func() string { e.clock.add(time.Hour); return e.signin("maria1@example.com") }
	for name, change := range map[string][]string{
		"wrong verifier": {"code_verifier", "x"},
		"other redirect": {"redirect_uri", "http://localhost:1/other"},
		"other client":   {"client_id", e.g.newClientID([]string{"http://localhost/x"})},
	} {
		if s, tk := e.token(with(e.codeForm(code()), change...)); s != 400 || tk.Error != "invalid_grant" {
			t.Errorf("%s: %d %+v", name, s, tk)
		}
	}
	c := code()
	if s, _ := e.token(e.codeForm(c)); s != 200 {
		t.Fatal("a good code must work")
	}
	if s, _ := e.token(e.codeForm(c)); s != 400 {
		t.Error("a code works once")
	}
	c = code()
	e.clock.add(codeTTL + time.Second)
	if s, _ := e.token(e.codeForm(c)); s != 400 {
		t.Error("a code expires")
	}
}
func TestRefreshRotation(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	first := e.tokens("maria1")
	form := func(tk string) url.Values {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tk}, "client_id": {e.authForm().Get("client_id")}}
	}
	if s, _ := e.token(with(form(first.Refresh), "client_id", e.g.newClientID([]string{"http://localhost/x"}))); s != 400 {
		t.Error("a refresh token belongs to its client")
	}
	s, second := e.token(form(first.Refresh))
	if s != 200 || second.Refresh == first.Refresh {
		t.Fatalf("%d %+v", s, second)
	}
	if s, _ := e.token(form(first.Refresh)); s != 200 {
		t.Error("a retry within the grace must work")
	}
	e.clock.add(reuseGrace + time.Second)
	if s, _ := e.token(form(first.Refresh)); s != 400 {
		t.Error("reuse must be refused")
	}
	if s, _ := e.token(form(second.Refresh)); s != 400 {
		t.Error("reuse must revoke the whole family")
	}
	if s := e.tokenStatus(second.Access, http.MethodPost, initialize); s != 401 {
		t.Errorf("access token of a revoked family: %d", s)
	}
}
func TestNames(t *testing.T) {
	for email, want := range map[string]string{"maria1@example.com": "maria1", "Mario.Rossi@example.com": "mariorossi", "bob@example.com": "bobapp",
		"al@example.com": "alappx", "12@example.com": "appxxx", "averyveryverylongname@example.com": "averyveryverylon"} {
		if got := baseName(email); got != want || !namePattern.MatchString(got) {
			t.Errorf("%s: %q, want %q", email, got, want)
		}
	}
	e := newEnv(t)
	e.cluster.users["bobapp"] = true     // a user of somebody else
	e.cluster.retained["bobapp1"] = true // known only when creating
	names := func(want ...string) {
		t.Helper()
		var got []string
		for _, a := range e.g.store.accounts() {
			got = append(got, a.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("names %v, want %v", got, want)
		}
	}
	e.register("bob@example.com")
	names("bobapp2")
	e.register("bob@other.com")
	names("bobapp2", "bobapp3")
	e.register("support@example.com")
	names("bobapp2", "bobapp3", "support1")
	if !e.cluster.users["bobapp"] || len(e.cluster.cleaned) != 0 {
		t.Error("the user of somebody else must be left alone")
	}
	if got := e.whoami(e.tokens("bobapp2").Access); got != "bobapp2" {
		t.Error(got)
	}
	e.cluster.failList = true
	if err := e.g.register("x@example.com", firstStarter, ""); err == nil {
		t.Error("without the list of the users no name can be given")
	}
}

func TestSimultaneousRegistrations(t *testing.T) {
	e := newEnv(t)
	e.g.cfg.SignupsPerHour, e.g.cfg.MaxAccounts, e.g.cfg.MaxPods = 100, 100, 100
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 8 people with the same name, each one with two clicks.
			email := fmt.Sprintf("samename@example%d.com", i/2)
			e.g.mu.Lock()
			e.g.logins[fmt.Sprint(i)] = &login{email: email, step: stepAccount, at: e.clock.now()}
			e.g.mu.Unlock()
			if err := e.g.register(email, firstStarter, ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	e.g.work.Wait()
	if n := len(e.g.store.accounts()); n != 8 || len(e.cluster.users) != 8 {
		t.Fatalf("%d accounts, %d users, want 8", n, len(e.cluster.users))
	}
	for id := range e.g.logins {
		if step, message := e.g.loginStatus(id); step != stepDone {
			t.Errorf("a page is left at %s %s", step, message)
		}
	}
}

func TestSignupLimits(t *testing.T) {
	e := newEnv(t)
	for i := range 3 {
		if err := e.g.register(fmt.Sprintf("a%d@example.com", i), firstStarter, "203.0.113.9"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.g.register("b@example.com", firstStarter, "203.0.113.9"); err == nil {
		t.Error("limit per address")
	}
	for i := range 2 {
		if err := e.g.register(fmt.Sprintf("c%d@example.com", i), firstStarter, ""); err != nil {
			t.Fatalf("an unknown address must not be limited as one: %v", err)
		}
	}
	for range 2 {
		if err := e.g.register("d@example.com", firstStarter, "203.0.113.10"); !errors.Is(err, errFull) {
			t.Errorf("limit of accounts: %v", err)
		}
	}
	e.g.work.Wait()
	full := 0
	for _, m := range e.mail.to("info@example.com") {
		if strings.Contains(m.Subject, "full") {
			full++
		}
	}
	if full != 1 {
		t.Errorf("%d notices of a full server, want 1", full)
	}
	for header, want := range map[string]string{"203.0.113.9, 10.42.0.7": "203.0.113.9", "10.42.0.1, 10.42.0.7": "", "": "",
		"1.2.3.4, 203.0.113.9, 10.42.0.7": "203.0.113.9", "2001:db8:1:2:3::4, 10.42.0.7": "2001:db8:1:2::"} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set("X-Forwarded-For", header)
		if got := clientAddr(r); got != want {
			t.Errorf("%q: %q, want %q", header, got, want)
		}
	}
}

func TestUndoOnFailure(t *testing.T) {
	e := newEnv(t)
	e.cluster.failPod = true
	if step, message := e.register("maria1@example.com"); step != stepFailed || !strings.Contains(message, "could not be created") {
		t.Fatal(step, message)
	}
	if e.cluster.users["maria1"] || len(e.mail.to("info@example.com")) != 0 {
		t.Fatal("a failed creation must leave no user and no notice")
	}
	// Trying again at once works on the same page with no code, and with the
	// same name.
	id := e.proven("maria1@example.com")
	e.cluster.failPod = false
	if err := e.g.proveLogin(id, "", ""); err != nil {
		t.Fatal(err)
	}
	e.g.work.Wait()
	if step, _ := e.g.loginStatus(id); step != stepDone {
		t.Fatal(step)
	}
	if a, _ := e.g.store.byEmail("maria1@example.com"); a.Name != "maria1" {
		t.Error(a.Name)
	}
	if len(e.g.store.accounts()) != 1 {
		t.Error("the failed account must go")
	}
}

func TestForget(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.account("maria1")
	e.account("bobby1")
	minute := func() { e.g.cleanup(false) }
	local := httptest.NewServer(e.g.localHandler())
	defer local.Close()
	forget := func(name string) error { return askForget(ctx, local.URL, name) }
	if err := forget("maria1"); err == nil || !strings.Contains(err.Error(), "still exists") {
		t.Errorf("a user that is there must be refused: %v", err)
	}
	// The gateway removes nothing by itself, not even when the user is gone.
	e.cluster.kubectlDelete("maria1")
	e.clock.add(100 * 24 * time.Hour)
	minute()
	minute()
	if a, _ := e.g.store.account("maria1"); a.State != stateActive || len(e.cluster.pods) != 2 {
		t.Fatal("nothing is removed by itself")
	}
	e.cluster.failList = true
	if forget("maria1") == nil {
		t.Error("an API that fails must not count as a missing user")
	}
	e.cluster.failList = false
	if resp, err := e.srv.Client().Post(e.srv.URL+"/forget/maria1", "", nil); err != nil || resp.StatusCode < 400 {
		t.Errorf("the public address must not have it: %v %v", resp, err)
	}
	if a, _ := e.g.store.account("maria1"); a.State != stateActive {
		t.Fatal("refused, yet removed")
	}
	tk := e.tokens("maria1")
	e.cluster.failDel = 1
	if forget("maria1") == nil {
		t.Error("a removal that failed must be told")
	}
	if err := forget("nobody1"); err != nil {
		t.Errorf("no account is fine: %v", err)
	}
	if _, ok := e.g.store.byEmail("maria1@example.com"); ok {
		t.Error("the email must be free at once")
	}
	// The app is out of reach at once, and the user is told why.
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: addBearer{e.srv.Client().Transport, tk.Access}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text := cs.InitializeResult().Instructions; !strings.Contains(text, goneNotice) {
		t.Errorf("instructions: %s", text)
	}
	if list, err := cs.ListTools(ctx, nil); err != nil || len(list.Tools) != 2 {
		t.Errorf("tools: %v %v", list, err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "whoami"})
	if err != nil || !res.IsError || res.Content[0].(*mcp.TextContent).Text != goneNotice || res.StructuredContent.(map[string]any)["trustant/disconnected"] != goneNotice {
		t.Errorf("a call must answer the notice: %+v %v", res, err)
	}
	cs.Close()
	refresh := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tk.Refresh}, "client_id": {e.authForm().Get("client_id")}}
	if s, _ := e.token(refresh); s != 400 {
		t.Errorf("no new access: %d", s)
	}
	if len(e.cluster.cleaned) != 0 {
		t.Error("cleaned after a failure")
	}
	if e.g.store.nameFree("maria1") {
		t.Error("the name is not free before everything is deleted")
	}
	if err := forget("maria1"); err != nil {
		t.Errorf("a second time goes on: %v", err)
	}
	if err := forget("maria1"); err != nil {
		t.Errorf("once done it is fine: %v", err)
	}
	if len(e.cluster.pods) != 1 || !slices.Contains(e.cluster.cleaned, "maria1") {
		t.Error("a failed removal must be tried again")
	}
	e.account("maria1") // at once, the same email and name again
	if s, _ := e.token(refresh); s != 400 {
		t.Error("the tokens of the old user must not reach the new one")
	}
	if _, _, ok := e.g.tokenUser(tk.Access); ok {
		t.Error("the old access token must not reach the new user")
	}
	e.clock.add(accessTTL + time.Second)
	if s := e.tokenStatus(tk.Access, http.MethodPost, initialize); s != 401 {
		t.Errorf("then the agent asks to connect again: %d", s)
	}
	if e.whoami(e.tokens("bobby1").Access) != "bobby1" {
		t.Error("the others stay")
	}
}

func TestRestart(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	tk := e.tokens("maria1")
	e.cluster.users["halfway1"] = true
	e.g.store.reserve(&Account{Name: "halfway1", Email: "h@example.com", State: stateCreating, Created: e.clock.now()}, 10)
	again, err := openStore(e.g.store.path, e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	g := newGateway(e.g.cfg, again, e.cluster, e.mail, e.clock.now)
	g.cleanup(true)
	if a, _ := again.account("halfway1"); a.Name != "" || e.cluster.users["halfway1"] {
		t.Error("a creation left by a restart must be undone")
	}
	if a, _, ok := g.tokenUser(tk.Access); !ok || a.Name != "maria1" {
		t.Error("the other accounts survive a restart")
	}
	if info, _ := os.Stat(again.path); info.Mode().Perm() != 0600 {
		t.Error("the state file must be 0600")
	}
	// The state of #311, with passwords.
	old := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(old, []byte(`{"client_key":"x","accounts":{"anna11":{"name":"anna11","email":"a@example.com","password":"p","state":"pending"}},"used_names":{"x":"2026-01-01T00:00:00Z"}}`), 0600)
	st, err := openStore(old, e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := st.account("anna11"); a.State != stateActive || st.s.ClientKey != "x" || st.s.Tokens == nil {
		t.Errorf("%+v", a)
	}
}

func TestPages(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.get(e.browser(), e.srv.URL+"/")
	if want := "https://claude.ai/customize/connectors?connectorName=Trustant&connectorUrl=" + url.QueryEscape(e.srv.URL+"/mcp") + "&modal=add-custom-connector"; resp.StatusCode != 302 || resp.Header.Get("Location") != want {
		t.Errorf("home: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body := e.get(e.srv.Client(), e.srv.URL+"/oauth/authorize?"+with(e.authForm(), "state", `"><script>x`).Encode())
	for _, want := range []string{"<title>Build for FREE a Full Stack App in Claude", "<h1>Build for FREE a Full Stack App in Claude</h1>", "Free hosting for 30 days", "to keep the app, and more:", "Your app is hosted while the subscription is active", `<a id="pricing-tab" href="https://trustant.ai/pricing/" target="_blank"`, `src="/static/logo-trustant-ai-white.png"`, `type="email"`, `href="/terms" target="_blank"`,
		`href="/privacy" target="_blank"`, `autocomplete="one-time-code"`, `role="progressbar"`, "Confirm and return to your agent",
		`href="https://trustant.ai/?buy=developer" target="_blank"`, `src="/static/tour.js"`, `value="&#34;&gt;&lt;script&gt;x"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	// form-action would stop the redirect to Claude that ends the sign-in.
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "script-src 'self' 'nonce-") || strings.Contains(csp, "form-action") || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("headers: %s", csp)
	}
	for redirect, want := range map[string]string{"https://claude.ai/api/mcp/auth_callback": "Claude", "https://chatgpt.com/connector/oauth/x": "ChatGPT", callback: "your agent"} {
		if got := (authRequest{Redirect: redirect}).Agent(); got != want {
			t.Errorf("%s: %s", redirect, got)
		}
	}
	// Every image of the animation is there.
	// The player takes the first image of the tour as its own: one put before
	// the stage (the logos of a price table, once) got the frames in its place.
	if at, stage := strings.Index(body, `<div class="tour"`), strings.Index(body, `<div class="tour-stage"`); at < 0 || stage < at || strings.Contains(body[at:stage], "<img") {
		t.Error("no image may come before the stage in the tour")
	}
	tour, _ := staticFiles.ReadFile("static/tour.js")
	for part, n := range map[string]int{"claude-": 6, "trustant-": 6, "deploy": 0, "control": 0} {
		if !strings.Contains(string(tour), "/static/tour/"+part) {
			t.Errorf("the animation does not use %s", part)
		}
		for i := range max(n, 1) {
			path := "/static/tour/" + part
			if n > 0 {
				path += fmt.Sprint(i + 1)
			}
			if resp, _ := e.get(e.srv.Client(), e.srv.URL+path+".webp"); resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/webp" {
				t.Errorf("%s: %d %s", path, resp.StatusCode, resp.Header.Get("Content-Type"))
			}
		}
	}
	resp, body = e.get(e.srv.Client(), e.srv.URL+"/privacy")
	for _, want := range []string{"<h1>Privacy Policy</h1>", "Last updated: January 2027", "12. The Trustant test service", "sent to <b>Together AI</b>", "Your Rights (GDPR)", "privacy@nuvolaris.io"} {
		if resp.StatusCode != 200 || !strings.Contains(body, want) {
			t.Errorf("the privacy policy (%d) lacks %q", resp.StatusCode, want)
		}
	}
	resp, body = e.get(e.srv.Client(), e.srv.URL+"/terms")
	for _, want := range []string{"development, testing and demonstration only", "at most 1 GB", "data in excess removed without notice", "includes no backups", "compliance with the GDPR", "hacking", "illegal purpose", "without notice", "free of charge for 30 days", "Build multiple apps on your machine", "Use local AI to build apps", "Package your apps", "€99/year", "connected to that email", "as long as your subscription is active", devKitURL, "contact you"} {
		if !strings.Contains(body, want) {
			t.Errorf("the terms lack %q", want)
		}
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error("no page may be embedded")
	}
	for path, want := range map[string]int{"/static/logo-trustant.png": 200, "/static/InterVariable.woff2": 200, "/static/": 404, "/static/tour/": 404, "/nothing": 404, "/mcp/key": 404, "/oauth/authorize": 400} {
		if resp, _ := e.get(e.srv.Client(), e.srv.URL+path); resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", path, resp.StatusCode, want)
		}
	}
}

// fakeCouch keeps documents as CouchDB does: a deleted one has a row only when
// asked by key.
func TestCleaner(t *testing.T) {
	type doc struct {
		rev     string
		deleted bool
	}
	dbs := map[string]map[string]doc{
		"openserverless_whisks":      {"bob/hello": {"1-a", false}, "bob/pkg/x": {"2-b", false}, "bob2/hello": {"1-c", false}, "bobby1/hello": {"1-c", false}},
		"openserverless_activations": {"bobby1x/1": {"1-c", false}},
		"openserverless_subjects":    {"bobby1": {"2-t", true}, "bobby12": {"1-l", false}},
	}
	for i := range 250 {
		dbs["openserverless_activations"][fmt.Sprintf("bobby1/%03d", i)] = doc{"1-a", false}
	}
	stuck := false
	couch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "admin" || p != "pw" {
			w.WriteHeader(401)
			return
		}
		parts := strings.Split(r.URL.Path, "/")
		db := dbs[parts[1]]
		if db == nil {
			w.WriteHeader(404)
			return
		}
		if parts[2] == "_purge" {
			var docs map[string][]string
			json.NewDecoder(r.Body).Decode(&docs)
			if len(docs) > 100 {
				w.WriteHeader(400)
				return
			}
			for id, revs := range docs {
				if !stuck && db[id].rev == revs[0] {
					delete(db, id)
				}
			}
			w.WriteHeader(201)
			io.WriteString(w, "{}")
			return
		}
		rows := []map[string]any{}
		row := func(id string) {
			rows = append(rows, map[string]any{"id": id, "key": id, "value": map[string]any{"rev": db[id].rev, "deleted": db[id].deleted}})
		}
		if q := r.FormValue("keys"); q != "" {
			var keys []string
			json.Unmarshal([]byte(q), &keys)
			for _, k := range keys {
				if _, ok := db[k]; ok {
					row(k)
				} else {
					rows = append(rows, map[string]any{"key": k, "error": "not_found"})
				}
			}
		} else {
			var from, to string
			json.Unmarshal([]byte(r.FormValue("startkey")), &from)
			json.Unmarshal([]byte(r.FormValue("endkey")), &to)
			for _, id := range slices.Sorted(maps.Keys(db)) {
				if id >= from && id < to && !db[id].deleted && len(rows) < 100 {
					row(id)
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"rows": rows})
	}))
	defer couch.Close()
	users := map[string]bool{"alive1": true}
	c := &cleaner{couch: couch.URL, user: "admin", password: "pw", client: couch.Client(),
		exists: func(_ context.Context, name string) (bool, error) { return users[name], nil }}
	srv := httptest.NewServer(c.handler())
	defer srv.Close()
	clean := (&kubeCluster{cfg: Config{CleanerURL: srv.URL}}).CleanUser
	for _, bad := range []string{"alive1", "openserverless", "whisk-system", "bob"} {
		if err := clean(context.Background(), bad); err == nil {
			t.Errorf("%s must be refused", bad)
		}
	}
	if err := clean(context.Background(), "bobby1"); err != nil {
		t.Fatal(err)
	}
	if err := clean(context.Background(), "bobby1"); err != nil {
		t.Errorf("nothing left is fine: %v", err)
	}
	if n := len(dbs["openserverless_whisks"]); n != 3 {
		t.Errorf("%d functions left, want 3", n)
	}
	if n := len(dbs["openserverless_activations"]); n != 1 {
		t.Errorf("%d activations left, want 1", n)
	}
	if _, ok := dbs["openserverless_subjects"]["bobby1"]; ok || len(dbs["openserverless_subjects"]) != 1 {
		t.Error("only the subject of the user must go")
	}
	if _, err := c.cleanRemoved(context.Background(), "alive1"); err != errUserExists {
		t.Errorf("trugw clean must refuse a user that is there: %v", err)
	}
	for _, args := range [][]string{{"clean", "openserverless"}, {"forget", "../x"}, {"clean"}, {"serve"}} {
		if command(context.Background(), args) == nil {
			t.Errorf("%v must be refused", args)
		}
	}
	dbs["openserverless_subjects"]["bobby1"], stuck = doc{"2-t", true}, true
	if err := clean(context.Background(), "bobby1"); err == nil {
		t.Error("a purge that does nothing is an error")
	}
}

func TestNotifyRegistration(t *testing.T) {
	var got []string
	status := http.StatusOK
	room := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost {
			t.Errorf("%s %v", r.Method, err)
		}
		if strings.HasPrefix(body.Input, "Trustant access") { // access_test.go
			return
		}
		got = append(got, body.Input)
		w.WriteHeader(status)
	}))
	defer room.Close()
	e := newEnv(t)
	e.g.cfg.NotifyURL = room.URL
	e.signin("maria@example.com")
	e.g.work.Wait()
	name := e.g.store.accounts()[0].Name
	want := "Trustant registration activated\nEmail: maria@example.com\nUser name: " + name + "\nHost: try.example.com\nStarter: trureact\nApplication: https://" + name + ".try.example.com"
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	e.signin("maria@example.com") // coming back is not a registration
	e.g.work.Wait()
	if len(got) != 1 {
		t.Errorf("notified again: %q", got)
	}
	status = http.StatusBadGateway // a failed notice does not fail the registration
	e.signin("paolo@example.com")
	e.g.work.Wait()
	if len(got) != 2 {
		t.Errorf("%d notices", len(got))
	}
	for _, a := range e.g.store.accounts() {
		if a.State != stateActive {
			t.Errorf("%s: %s", a.Name, a.State)
		}
	}
}

func TestSleepAndWake(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	ctx := context.Background()
	if s := e.mcpStatus("maria1", http.MethodPost, initialize); s != 200 {
		t.Fatal(s)
	}
	e.clock.add(29 * time.Minute)
	e.g.pods.stopIdle(ctx)
	if e.cluster.scale["maria1"] != 1 {
		t.Fatal("stopped too early")
	}
	poll := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"app_version","arguments":{}}}`
	e.mcpStatus("maria1", http.MethodPost, poll) // an open view is not activity
	e.clock.add(2 * time.Minute)
	e.g.pods.stopIdle(ctx)
	if e.cluster.scale["maria1"] != 0 {
		t.Fatal("not stopped")
	}
	starts := e.cluster.starts
	if s := e.mcpStatus("maria1", http.MethodGet, ""); s != 405 {
		t.Errorf("GET on a sleeping pod: %d", s)
	}
	if s := e.mcpStatus("maria1", http.MethodPost, poll); s != 404 {
		t.Errorf("poll on a sleeping pod: %d", s)
	}
	if e.cluster.starts != starts {
		t.Error("neither may wake it")
	}
	if s := e.mcpStatus("maria1", http.MethodPost, initialize); s != 200 || e.cluster.starts != starts+1 {
		t.Errorf("a request wakes it: %d", s)
	}
}

func TestReadyMeansReachable(t *testing.T) {
	pod := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	if !answers(context.Background(), pod.URL) {
		t.Error("a pod that answers is ready")
	}
	pod.Close()
	if answers(context.Background(), pod.URL) {
		t.Error("a pod that cannot be reached is not ready")
	}
}

func TestPodLimit(t *testing.T) {
	e := newEnv(t)
	for _, n := range []string{"alice1", "bobby1", "carol1"} { // 2 pods at most
		e.account(n)
	}
	if s := e.mcpStatus("carol1", http.MethodPost, initialize); s != 503 {
		t.Fatalf("no room: %d", s)
	}
	e.clock.add(31 * time.Minute)
	e.g.pods.stopIdle(context.Background())
	if s := e.mcpStatus("carol1", http.MethodPost, initialize); s != 200 {
		t.Fatalf("room again: %d", s)
	}
}

func TestFastmail(t *testing.T) {
	var sent []string
	refuse := false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			return
		}
		if r.Method == http.MethodGet {
			fmt.Fprintf(w, `{"apiUrl":%q,"primaryAccounts":{%q:"a",%q:"a"}}`, srv.URL+"/api", jmapMail, jmapSubmission)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), "Mailbox/query") {
			io.WriteString(w, `{"methodResponses":[["Mailbox/query",{"ids":["drafts"]},"0"],["Identity/get",{"list":[{"id":"i0","email":"me@example.com"},{"id":"i1","email":"noreply@example.com"}]},"1"]]}`)
			return
		}
		sent = append(sent, string(b))
		if refuse {
			io.WriteString(w, `{"methodResponses":[["Email/set",{"created":{"m":{"id":"e"}}},"0"],["EmailSubmission/set",{"notCreated":{"s":{"type":"forbiddenFrom"}}},"1"]]}`)
			return
		}
		io.WriteString(w, `{"methodResponses":[["Email/set",{"created":{"m":{"id":"e"}}},"0"],["EmailSubmission/set",{"created":{"s":{"id":"s"}}},"1"],["Email/set",{"destroyed":["e"]},"1"]]}`)
	}))
	defer srv.Close()
	f := newFastmail("tok", "noreply@example.com", srv.URL)
	m := Mail{To: "a@example.com", Subject: "s", Text: "t", HTML: "h"}
	if err := f.Send(context.Background(), m); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sent[0], `"cc"`) || strings.Contains(sent[0], `"bcc"`) || !strings.Contains(sent[0], `"identityId":"i1"`) {
		t.Errorf("request: %s", sent[0])
	}
	refuse = true
	if err := f.Send(context.Background(), m); err == nil {
		t.Error("a refused submission is an error")
	}
	f.from = "other@else.com"
	if err := f.Send(context.Background(), m); err == nil || !strings.Contains(err.Error(), "not an identity") {
		t.Error(err)
	}
	f.token = "bad"
	if err := f.Send(context.Background(), m); err == nil || strings.Contains(err.Error(), "bad") {
		t.Errorf("an error without the token: %v", err)
	}
}

func TestConfig(t *testing.T) {
	m := map[string]string{"DOMAIN": "try.example.com", "PROVISIONING_TOKEN": "p", "USER_IMAGE": "i", "FASTMAIL_TOKEN": "f", "MAIL_FROM": "a@b.c"}
	get := func(k string) string { return m[k] }
	c, err := loadConfig(get)
	if err != nil ||
		c.CleanerURL != "http://trugw-cleaner.openserverless.svc.cluster.local:8080" || c.MailNotify != "info@trustant.ai" || c.NotifyURL != "https://trustant.ai/v1/notify" || c.MaxPods != 20 || c.appURL("x") != "https://x.try.example.com" {
		t.Fatalf("%+v %v", c, err)
	}
	for k := range m {
		v := m[k]
		m[k] = ""
		if _, err := loadConfig(get); err == nil {
			t.Errorf("%s is required", k)
		}
		m[k] = v
	}
	if len(c.Starters) != 1 || c.Starters[0] != firstStarter {
		t.Errorf("starters %v", c.Starters)
	}
	m["STARTERS"] = "trureact, truerp"
	if c, err := loadConfig(get); err != nil || strings.Join(c.Starters, " ") != "trureact truerp" {
		t.Errorf("starters %v %v", c.Starters, err)
	}
	for k, v := range map[string]string{"IDLE": "1 day", "MAX_PODS": "0", "STARTERS": "trureact,../x", "STARTERS ": ""} {
		if k == "STARTERS " {
			k, v = "STARTERS", "truerp,truerp"
		}
		m[k] = v
		if _, err := loadConfig(get); err == nil {
			t.Errorf("invalid %s accepted", k)
		}
		delete(m, k)
	}
}

// TestUserPodManifests guards the isolation of the user pods.
func TestUserPodManifests(t *testing.T) {
	k := &kubeCluster{cfg: Config{Domain: "try.example.com", OpsDomain: "miniops.me", OpsNamespace: "openserverless", PodNamespace: "trustant-users",
		UserImage: "img", PodCPU: "1", PodMemory: "2Gi"}}
	all, _ := json.Marshal(k.manifests(Account{Name: "maria1", PodToken: "tok"}, "pw", "10.43.0.9")[3].body)
	for _, want := range []string{`"automountServiceAccountToken":false`, `"runAsNonRoot":true`, `"allowPrivilegeEscalation":false`, `"drop":["ALL"]`,
		`"memory":"2Gi"`, `"replicas":0`, `"maria1.miniops.me"`, `"openserverless.svc.cluster.local"`, `"subPath":"workbench"`} {
		if !strings.Contains(string(all), want) {
			t.Errorf("the Deployment lacks %s", want)
		}
	}
	for starter, want := range map[string]string{"": "trustable-ai/trureact", "truerp": "trustable-ai/truerp"} {
		secret, _ := json.Marshal(k.manifests(Account{Name: "maria1", PodToken: "tok", Starter: starter}, "pw", "10.43.0.9")[0].body)
		if !strings.Contains(string(secret), `"TRUSTANT_HOSTED_STARTER":"`+want+`"`) {
			t.Errorf("starter %q: %s", starter, secret)
		}
	}
	if strings.Contains(string(all), `"pw"`) || strings.Contains(string(all), `"tok"`) {
		t.Error("secrets belong in the Secret")
	}
}

// TestDisable: the agent turns the cloud version off to work with the desktop
// one, with the SDK's own client; a new connection has it again.
func TestDisable(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	e := newEnv(t)
	ctx := context.Background()
	e.account("maria1")
	e.account("bobby1")
	access := e.tokens("maria1").Access
	changed := make(chan struct{}, 10)
	connect := func() *mcp.ClientSession {
		t.Helper()
		cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, &mcp.ClientOptions{
			ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) { changed <- struct{}{} },
		}).Connect(ctx, &mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp", HTTPClient: &http.Client{Transport: addBearer{e.srv.Client().Transport, access}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cs.Close() })
		return cs
	}
	tools := func(cs *mcp.ClientSession) string {
		t.Helper()
		list, err := cs.ListTools(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tool := range list.Tools {
			names = append(names, tool.Name)
		}
		slices.Sort(names)
		return strings.Join(names, " ")
	}
	call := func(cs *mcp.ClientSession, name string) (string, bool) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return res.Content[0].(*mcp.TextContent).Text, res.IsError
	}

	cs := connect()
	if got := tools(cs); got != "disable whoami" {
		t.Fatalf("tools: %s", got)
	}
	if text, bad := call(cs, "disable"); bad || text != disabledDone {
		t.Fatalf("disable: %s", text)
	}
	select {
	case <-changed:
	case <-time.After(5 * time.Second):
		t.Error("the agent must be told that the tools changed")
	}
	if got := tools(cs); got != "" {
		t.Errorf("tools while disabled: %s", got)
	}
	if text, bad := call(cs, "whoami"); !bad || !strings.Contains(text, "Trustant Desktop") {
		t.Errorf("a call must send to the desktop version: %s", text)
	}
	if e.whoami(e.tokens("bobby1").Access) != "bobby1" {
		t.Error("the other accounts stay on")
	}
	again := connect()
	if got := tools(again); got != "disable whoami" {
		t.Errorf("a new connection has the tools: %s", got)
	}
	if text, _ := call(again, "whoami"); text != "maria1" {
		t.Errorf("new connection: %s", text)
	}
	for _, want := range []string{"maria1: new connection, cloud ENABLED", "maria1: cloud DISABLED by the agent", `maria1: call to "whoami" refused, cloud DISABLED`} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log: no %q", want)
		}
	}
	if strings.Contains(logs.String(), access) || strings.Contains(logs.String(), "bobby1: cloud") {
		t.Error("log: a token, or the wrong account")
	}
}

// With MCP sessions (before protocol 2026-07-28) only the session that called
// disable is off, and no pod is needed to say so.
func TestDisableSession(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	access := e.tokens("maria1").Access
	send := func(method, session, body string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest(method, e.srv.URL+"/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+access)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if session != "" {
			req.Header.Set("Mcp-Session-Id", session)
		}
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Mcp-Session-Id"), string(data)
	}
	open := func() string {
		t.Helper()
		status, id, body := send("POST", "", initialize)
		if status != 200 || id == "" {
			t.Fatalf("initialize: %d %q %s", status, id, body)
		}
		send("POST", id, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
		return id
	}
	const disable = `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"disable","arguments":{}}}`
	const whoami = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"whoami","arguments":{}}}`
	one, two := open(), open()
	if _, _, body := send("POST", one, disable); !strings.Contains(body, "tools/list_changed") || !strings.Contains(body, "now disabled") {
		t.Fatalf("disable: %s", body)
	}
	open() // a new session does not turn the first on
	if _, _, body := send("POST", one, whoami); !strings.Contains(body, "Trustant Desktop") {
		t.Errorf("the session is disabled: %s", body)
	}
	if _, _, body := send("POST", two, whoami); !strings.Contains(body, "maria1") {
		t.Errorf("the other session is not: %s", body)
	}
	e.clock.add(31 * time.Minute)
	e.g.pods.stopIdle(context.Background())
	starts := e.cluster.starts
	if _, _, body := send("POST", one, whoami); !strings.Contains(body, "Trustant Desktop") || e.cluster.starts != starts {
		t.Errorf("no pod is needed: %s", body)
	}
	e.clock.add(disabledFor + time.Minute)
	e.g.disabled.prune(e.clock.now())
	if len(e.g.disabled.last) != 0 {
		t.Error("a forgotten session must be dropped")
	}
}

func TestWithDisable(t *testing.T) {
	for in, added := range map[string]bool{
		`{"jsonrpc":"2.0","id":1,"result":{"tools":[]}}`:                  true,
		`{"jsonrpc":"2.0","id":1,"result":{"tools":[],"nextCursor":"x"}}`: false,
		`{"jsonrpc":"2.0","id":1,"error":{"code":1,"message":"no"}}`:      false,
		`{"jsonrpc":"2.0","method":"notifications/message"}`:              false,
		`not json`: false,
	} {
		out := string(withDisable([]byte(in)))
		if strings.Contains(out, `"name":"disable"`) != added || !added && out != in {
			t.Errorf("%s: %s", in, out)
		}
	}
}

// One app per email: a WhisksUser already made for the email, unknown to the
// store, stops a second app.
func TestOneAppPerEmail(t *testing.T) {
	e := newEnv(t)
	e.cluster.users["someone"], e.cluster.emails["someone"] = true, "Dup@Example.com"
	if err := e.g.register("dup@example.com", firstStarter, ""); !errors.Is(err, errEmailTaken) {
		t.Errorf("a second app for the email: %v", err)
	}
	e.g.work.Wait()
	if len(e.g.store.accounts()) != 0 || len(e.cluster.users) != 1 {
		t.Errorf("something was created: %v %v", e.g.store.accounts(), e.cluster.users)
	}
	// The owner of an account still gets in, and another email gets its app.
	for range 2 {
		if step, message := e.register("maria@example.com"); step != stepDone {
			t.Errorf("maria: %s %s", step, message)
		}
	}
	if len(e.g.store.accounts()) != 1 || len(e.cluster.users) != 2 {
		t.Errorf("maria must have one app: %v %v", e.g.store.accounts(), e.cluster.users)
	}
}

// Emails are stored and compared in one form, and a taken email gets no code.
func TestNormalEmail(t *testing.T) {
	for email, want := range map[string]string{" Maria.Rossi+Shop@Example.com ": "maria.rossi@example.com", "m.a.r.i.a+x+y@gmail.com": "maria@gmail.com",
		"Ma.Ria@GoogleMail.com": "maria@gmail.com", "plain@example.com": "plain@example.com", "nothing": "nothing"} {
		if got := normalEmail(email); got != want {
			t.Errorf("%q: %q, want %q", email, got, want)
		}
	}
	e := newEnv(t)
	// The code goes to the address as typed; the account has the normal one.
	if step, message := e.register("ma.ria+one@gmail.com"); step != stepDone {
		t.Fatalf("%s %s", step, message)
	}
	if step, message := e.register("maria+two@googlemail.com"); step != stepDone {
		t.Fatalf("%s %s", step, message)
	}
	accounts := e.g.store.accounts()
	if len(accounts) != 1 || accounts[0].Email != "maria@gmail.com" || len(e.cluster.users) != 1 || e.cluster.emails[accounts[0].Name] != "maria@gmail.com" {
		t.Errorf("one app for the same person: %+v %v", accounts, e.cluster.emails)
	}
	// An email that a user of the cluster has, and no account here: no code.
	e.cluster.users["someone"], e.cluster.emails["someone"] = true, "D.up+old@GMail.com"
	sent := len(e.mail.sent)
	if _, err := e.g.startLogin(context.Background(), "dup+new@googlemail.com", firstStarter, ""); !errors.Is(err, errEmailTaken) {
		t.Errorf("a code for a taken email: %v", err)
	}
	if len(e.mail.sent) != sent {
		t.Error("a mail was sent for a taken email")
	}
	// An account stored as typed, before, is found by its normal form.
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(`{"accounts":{"old":{"name":"old","email":"O.ld+x@Gmail.com","state":"active"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(path, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := st.byEmail("old@gmail.com"); !ok || a.Name != "old" {
		t.Errorf("the old account is not found: %+v %v", a, ok)
	}
}

// TestStarters: the link chooses the starter, the connector's path carries it
// to the connect page, and a new account keeps it.
func TestStarters(t *testing.T) {
	e := newEnv(t)
	for query, want := range map[string]string{"": "/mcp", "?trureact": "/mcp", "?truerp": "/mcp/truerp", "?truerp=": "/mcp/truerp",
		"?utm_source=x&truerp": "/mcp/truerp", "?utm_source=truerp": "/mcp", "?nope": "/mcp", "?../x": "/mcp"} {
		resp, _ := e.get(e.browser(), e.srv.URL+"/"+query)
		loc, err := resp.Location()
		if err != nil || loc.Query().Get("connectorUrl") != e.srv.URL+want {
			t.Errorf("/%s: %v %v", query, loc, err)
		}
	}
	const meta = "/.well-known/oauth-protected-resource"
	for _, endpoint := range []string{"/mcp", "/mcp/trureact", "/mcp/truerp"} {
		resp, _ := e.get(e.srv.Client(), e.srv.URL+endpoint)
		if resp.StatusCode != 401 || !strings.Contains(resp.Header.Get("WWW-Authenticate"), `resource_metadata="`+e.srv.URL+meta+endpoint+`"`) {
			t.Errorf("%s: %d %q", endpoint, resp.StatusCode, resp.Header.Get("WWW-Authenticate"))
		}
		_, body := e.get(e.srv.Client(), e.srv.URL+meta+endpoint)
		var m struct{ Resource string }
		if json.Unmarshal([]byte(body), &m); m.Resource != e.srv.URL+endpoint {
			t.Errorf("%s: metadata %s", endpoint, body)
		}
		if resp, _ := e.get(e.srv.Client(), e.srv.URL+"/.well-known/oauth-authorization-server"+endpoint); resp.StatusCode != 200 {
			t.Errorf("%s: server metadata %d", endpoint, resp.StatusCode)
		}
	}
	for _, path := range []string{"/mcp/nope", "/mcp/truerp/x", meta + "/mcp/nope"} {
		if resp, _ := e.get(e.srv.Client(), e.srv.URL+path); resp.StatusCode != 404 {
			t.Errorf("%s: %d", path, resp.StatusCode)
		}
	}

	// connect is the page's own requests, up to the end of the creation.
	connect := func(email, resource string) (id string, progress map[string]string) {
		t.Helper()
		form := url.Values{"email": {email}, "terms": {"yes"}, "privacy": {"yes"}}
		if resource != "" {
			form.Set("resource", e.srv.URL+resource)
		}
		var r map[string]string
		_, body := e.post(e.srv.Client(), "/connect/email", form)
		if json.Unmarshal([]byte(body), &r); r["id"] == "" {
			t.Fatalf("%s: %s", email, body)
		}
		id = r["id"]
		if resp, body := e.post(e.srv.Client(), "/connect/code", url.Values{"id": {id}, "code": {e.code(email)}}); resp.StatusCode != 200 {
			t.Fatalf("%s: %s", email, body)
		}
		e.g.work.Wait()
		_, body = e.post(e.srv.Client(), "/connect/progress", url.Values{"id": {id}})
		json.Unmarshal([]byte(body), &progress)
		return id, progress
	}
	e.g.pods.max = 10 // three users, in any order
	for email, c := range map[string][2]string{"erpuser@example.com": {"/mcp/truerp", "truerp"}, "reactuser@example.com": {"/mcp", "trureact"}, "nouser@example.com": {"", "trureact"}} {
		_, p := connect(email, c[0])
		if a, _ := e.g.store.byEmail(email); a.Starter != c[1] || p["step"] != stepDone || p["message"] != "" {
			t.Errorf("%s: %+v %v", email, a, p)
		}
	}
	// The page has the resource in both forms, and the whole sign-in works with it.
	form := with(e.authForm(), "resource", e.srv.URL+"/mcp/truerp")
	if _, body := e.get(e.srv.Client(), e.srv.URL+"/oauth/authorize?"+form.Encode()); strings.Count(body, `name="resource" value="`+e.srv.URL+`/mcp/truerp"`) != 2 {
		t.Error("the page does not carry the starter")
	}
	// Who has an app keeps it, and is told.
	id, p := connect("reactuser@example.com", "/mcp/truerp")
	if a, _ := e.g.store.byEmail("reactuser@example.com"); a.Starter != "trureact" || p["step"] != stepDone || !strings.Contains(p["message"], "made from trureact") {
		t.Errorf("%+v %v", a, p)
	}
	resp, body := e.post(e.browser(), "/connect/confirm", with(form, "id", id))
	loc, err := resp.Location()
	if err != nil {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	status, tk := e.token(with(e.codeForm(loc.Query().Get("code")), "resource", e.srv.URL+"/mcp/truerp"))
	if status != 200 {
		t.Fatalf("token: %d %+v", status, tk)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: e.srv.URL + "/mcp/truerp", HTTPClient: &http.Client{Transport: addBearer{e.srv.Client().Transport, tk.Access}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	if r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "whoami"}); err != nil || r.Content[0].(*mcp.TextContent).Text != "reactuser" {
		t.Errorf("%v %v", r, err)
	}
	if resp, _ := e.post(e.srv.Client(), "/connect/email", url.Values{"email": {"z@example.com"}, "terms": {"yes"}, "privacy": {"yes"}, "resource": {e.srv.URL + "/mcp/nope"}}); resp.StatusCode != 400 {
		t.Errorf("unknown resource: %d", resp.StatusCode)
	}
	if (Account{}).starter() != firstStarter {
		t.Error("an old account was made from trureact")
	}
}
