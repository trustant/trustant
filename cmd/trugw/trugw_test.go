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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------------------------------------------------------------------------
// Fakes
// ---------------------------------------------------------------------------

type fakeCluster struct {
	mu       sync.Mutex
	t        *testing.T
	users    map[string]bool
	retained map[string]bool // refused by the provisioning API with 409
	pods     map[string]*httptest.Server
	tokens   map[string]string // pod token by user
	scale    map[string]int
	starts   int
	failPod  bool
	failDel  int // deletions that fail before one works
	failList bool
	cleaned  []string
}

func newFakeCluster(t *testing.T) *fakeCluster {
	return &fakeCluster{t: t, users: map[string]bool{}, retained: map[string]bool{}, pods: map[string]*httptest.Server{},
		tokens: map[string]string{}, scale: map[string]int{}}
}

func (f *fakeCluster) Users(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failList {
		return nil, errors.New("API down")
	}
	return slices.Collect(maps.Keys(f.users)), nil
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
	f.users[name] = true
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
		MaxAccounts: 5, MaxPods: 2, SignupsPerAddr: 3, SignupsPerHour: 10, Idle: 30 * time.Minute,
		FrameAncestors: "https://trustant.example"}
	store, err := openStore(filepath.Join(t.TempDir(), "state.json"), e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	e.g = newGateway(cfg, store, e.cluster, e.mail, e.clock.now)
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

// register sends the form and waits for the end of the creation.
func (e *env) register(email string) (step, message string) {
	e.Helper()
	id, err := e.g.register(email, "")
	if err != nil {
		e.Fatalf("%s: %v", email, err)
	}
	e.g.work.Wait()
	return e.g.jobStatus(id)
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

func (e *env) key(name string) string {
	a, _ := e.g.store.account(name)
	return a.Key
}

func (e *env) mcpStatus(name, method, body string) int {
	e.Helper()
	return e.keyStatus("/"+e.key(name), method, body)
}

func (e *env) keyStatus(path, method, body string) int {
	e.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+"/mcp"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		e.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (e *env) whoami(address string) string {
	e.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "1"}, nil).Connect(context.Background(),
		&mcp.StreamableClientTransport{Endpoint: address, HTTPClient: e.srv.Client()}, nil)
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

var addressRe = regexp.MustCompile(`(?m)^https://\S+/mcp/\S+$`)

// TestFullFlow is the form, the progress, the mail, and the MCP client at the
// address of the mail, with no sign-in.
func TestFullFlow(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	e := newEnv(t)
	form := url.Values{"email": {" Maria.Rossi@example.com "}, "terms": {"yes"}, "privacy": {"yes"}}
	resp, body := e.post(e.srv.Client(), "/register", form)
	var answer struct{ ID, Error string }
	if json.Unmarshal([]byte(body), &answer); resp.StatusCode != 200 || answer.ID == "" {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	e.g.work.Wait()
	if _, body := e.get(e.srv.Client(), e.srv.URL+"/progress?id="+answer.ID); !strings.Contains(body, `"step":"done"`) {
		t.Fatal(body)
	}
	mails := e.mail.to("maria.rossi@example.com")
	if len(mails) != 1 {
		t.Fatalf("%d mails", len(mails))
	}
	address := addressRe.FindString(mails[0].Text)
	if got := e.whoami(address); got != "mariarossi" {
		t.Fatalf("reached %q", got)
	}
	if a, _ := e.g.store.account("mariarossi"); a.Terms.IsZero() || a.State != stateActive {
		t.Errorf("%+v", a)
	}
	// The same email again: the same mail, nothing new.
	if step, _ := e.register("maria.rossi@example.com"); step != stepDone {
		t.Error(step)
	}
	if mails := e.mail.to("maria.rossi@example.com"); len(mails) != 2 || mails[1].Text != mails[0].Text || len(e.g.store.accounts()) != 1 {
		t.Error("a second registration must send the same address")
	}
	if key := e.key("mariarossi"); key == "" || strings.Contains(logs.String(), key) {
		t.Errorf("the key must not be logged: %s", logs.String())
	}
	if _, body := e.get(e.srv.Client(), e.srv.URL+"/progress?id=nope"); !strings.Contains(body, `"failed"`) {
		t.Error(body)
	}
}

func TestFormRules(t *testing.T) {
	e := newEnv(t)
	good := url.Values{"email": {"a@example.com"}, "terms": {"yes"}, "privacy": {"yes"}}
	for name, change := range map[string][2]string{"no terms": {"terms", ""}, "no privacy": {"privacy", ""}, "no email": {"email", ""}, "bad email": {"email", "a@b"}} {
		form := maps.Clone(good)
		form.Set(change[0], change[1])
		if resp, body := e.post(e.srv.Client(), "/register", form); resp.StatusCode != 400 || !strings.Contains(body, `"error"`) {
			t.Errorf("%s: %d %s", name, resp.StatusCode, body)
		}
	}
	for header, value := range map[string]string{"Sec-Fetch-Site": "same-site", "Origin": "https://maria1.try.example.com"} {
		req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/register", strings.NewReader(good.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(header, value)
		resp, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s %s: %d", header, value, resp.StatusCode)
		}
	}
	if len(e.g.store.accounts()) != 0 {
		t.Error("a refused form must create nothing")
	}
}

func TestMails(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	user, info := e.mail.to("maria1@example.com"), e.mail.to("info@example.com")
	if len(user) != 1 || len(info) != 1 || len(e.mail.sent) != 2 {
		t.Fatalf("%d mails to the user, %d to info, %d in all", len(user), len(info), len(e.mail.sent))
	}
	address := e.srv.URL + "/mcp/" + e.key("maria1")
	for _, want := range []string{"Click here to add Trustant to Claude", "Show Trustant app", "build what you want", "for testing only",
		"removed at any time without notice", "illegal purposes", "Get the Developer Kit", "Use local AI", devKitURL, e.srv.URL + "/terms", address, "connectorUrl=" + url.QueryEscape(address)} {
		if !strings.Contains(user[0].Text, want) || !strings.Contains(user[0].HTML, want) {
			t.Errorf("the mail lacks %q", want)
		}
	}
	for _, want := range []string{"maria1@example.com", "https://maria1.try.example.com", "delete whisksuser maria1"} {
		if !strings.Contains(info[0].Text, want) {
			t.Errorf("the notice lacks %q", want)
		}
	}
	if strings.Contains(info[0].Text, e.key("maria1")) {
		t.Error("the notice must not have the address")
	}
	for range 3 {
		e.register("maria1@example.com")
	}
	if _, err := e.g.register("maria1@example.com", ""); err == nil || len(e.mail.to("maria1@example.com")) != 4 {
		t.Errorf("repeated mails must be limited: %v", err)
	}
}

func TestMailFailureKeepsTheAccount(t *testing.T) {
	e := newEnv(t)
	e.mail.fail = true
	if step, message := e.register("maria1@example.com"); step != stepFailed || !strings.Contains(message, "could not be sent") {
		t.Fatal(step, message)
	}
	e.mail.fail = false
	if step, _ := e.register("maria1@example.com"); step != stepDone || len(e.g.store.accounts()) != 1 {
		t.Fatal("trying again must send the mail of the same account")
	}
}

func TestUsersAreIsolated(t *testing.T) {
	e := newEnv(t)
	e.account("alice1")
	e.account("bobby1")
	for _, name := range []string{"alice1", "bobby1"} {
		if got := e.whoami(e.srv.URL + "/mcp/" + e.key(name)); got != name {
			t.Errorf("%s reached %s", name, got)
		}
	}
	// Never 401: the client would look for a sign-in.
	for _, bad := range []string{"", "/", "/nope", "/alice1", "/" + e.cluster.tokens["alice1"], "/" + e.key("alice1") + "x", "/" + e.key("alice1") + "/x"} {
		if s := e.keyStatus(bad, http.MethodPost, initialize); s != http.StatusNotFound {
			t.Errorf("/mcp%s: %d", bad, s)
		}
	}
	if resp, _ := e.get(e.srv.Client(), e.srv.URL+"/.well-known/oauth-protected-resource/mcp"); resp.StatusCode != 404 {
		t.Error("there is no sign-in to discover")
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
	if got := e.whoami(e.srv.URL + "/mcp/" + e.key("bobapp2")); got != "bobapp2" {
		t.Error(got)
	}
	e.cluster.failList = true
	if _, err := e.g.register("x@example.com", ""); err == nil {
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
			if _, err := e.g.register(fmt.Sprintf("samename@example%d.com", i/2), ""); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	e.g.work.Wait()
	if n := len(e.g.store.accounts()); n != 8 || len(e.cluster.users) != 8 {
		t.Fatalf("%d accounts, %d users, want 8", n, len(e.cluster.users))
	}
	for id := range e.g.jobs {
		if step, message := e.g.jobStatus(id); step != stepDone {
			t.Errorf("a page is left at %s %s", step, message)
		}
	}
}

func TestSignupLimits(t *testing.T) {
	e := newEnv(t)
	for i := range 3 {
		if _, err := e.g.register(fmt.Sprintf("a%d@example.com", i), "203.0.113.9"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.g.register("b@example.com", "203.0.113.9"); err == nil {
		t.Error("limit per address")
	}
	for i := range 2 {
		if _, err := e.g.register(fmt.Sprintf("c%d@example.com", i), ""); err != nil {
			t.Fatalf("an unknown address must not be limited as one: %v", err)
		}
	}
	for range 2 {
		if _, err := e.g.register("d@example.com", "203.0.113.10"); !errors.Is(err, errFull) {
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
	if e.cluster.users["maria1"] || len(e.mail.sent) != 0 {
		t.Fatal("a failed creation must leave no user and send nothing")
	}
	// Trying again at once works, though the old name still rests.
	e.cluster.failPod = false
	if step, _ := e.register("maria1@example.com"); step != stepDone {
		t.Fatal(step)
	}
	if a, _ := e.g.store.byEmail("maria1@example.com"); a.Name != "maria11" {
		t.Error(a.Name)
	}
	e.clock.add(nameRest)
	e.g.cleanup(false)
	if !e.g.store.nameFree("maria1") || len(e.g.store.accounts()) != 1 {
		t.Error("the failed account must go")
	}
}

func TestRemovalByHand(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.account("maria1")
	e.account("bobby1")
	key := e.key("maria1")
	minute := func() { e.g.watch(ctx); e.g.cleanup(false) }
	e.clock.add(100 * 24 * time.Hour)
	minute()
	minute()
	if len(e.cluster.pods) != 2 {
		t.Fatal("nothing is removed by itself")
	}
	// An API that fails, or one list without the user, removes nothing.
	e.cluster.failList = true
	minute()
	minute()
	e.cluster.failList = false
	delete(e.cluster.users, "maria1")
	minute()
	e.cluster.users["maria1"] = true
	minute()
	delete(e.cluster.users, "maria1")
	minute()
	if a, _ := e.g.store.account("maria1"); a.State != stateActive {
		t.Fatal("two lists in a row are needed")
	}
	e.cluster.kubectlDelete("maria1")
	e.cluster.failDel = 1
	minute()
	if s := e.keyStatus("/"+key, http.MethodPost, initialize); s != 404 {
		t.Errorf("the address must be dead at once: %d", s)
	}
	if len(e.cluster.cleaned) != 0 {
		t.Error("cleaned after a failure")
	}
	minute()
	if len(e.cluster.pods) != 1 || !slices.Contains(e.cluster.cleaned, "maria1") {
		t.Error("a failed removal must be tried again")
	}
	if e.g.store.nameFree("maria1") {
		t.Error("the name must rest")
	}
	e.clock.add(nameRest)
	minute()
	e.account("maria1") // the same email and name again
	if e.key("maria1") == key {
		t.Error("a new account has a new address")
	}
	if e.whoami(e.srv.URL+"/mcp/"+e.key("bobby1")) != "bobby1" {
		t.Error("the others stay")
	}
}

// An account being created has no user yet: it is not a removed one.
func TestWatchIgnoresCreations(t *testing.T) {
	e := newEnv(t)
	e.g.store.reserve(&Account{Name: "halfway1", Email: "h@example.com", State: stateCreating, Created: e.clock.now()}, 10)
	for range 3 {
		e.g.watch(context.Background())
		e.g.cleanup(false)
	}
	if a, _ := e.g.store.account("halfway1"); a.State != stateCreating {
		t.Fatal(a.State)
	}
}

func TestRestart(t *testing.T) {
	e := newEnv(t)
	e.account("maria1")
	e.cluster.users["halfway1"] = true
	e.g.store.reserve(&Account{Name: "halfway1", Email: "h@example.com", Key: "k", State: stateCreating, Created: e.clock.now()}, 10)
	again, err := openStore(e.g.store.path, e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	g := newGateway(e.g.cfg, again, e.cluster, e.mail, e.clock.now)
	g.cleanup(true)
	if a, _ := again.account("halfway1"); a.State != stateRemoving || e.cluster.users["halfway1"] {
		t.Error("a creation left by a restart must be undone")
	}
	if a, ok := again.byKey(e.key("maria1")); !ok || a.Name != "maria1" {
		t.Error("the other accounts survive a restart")
	}
	if info, _ := os.Stat(again.path); info.Mode().Perm() != 0600 {
		t.Error("the state file must be 0600")
	}
	// The state of #311: passwords, no key.
	old := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(old, []byte(`{"client_key":"x","accounts":{"anna11":{"name":"anna11","email":"a@example.com","password":"p","state":"pending"}},"used_names":{"x":"2026-01-01T00:00:00Z"}}`), 0600)
	st, err := openStore(old, e.clock.now)
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := st.account("anna11"); a.State != stateActive || len(a.Key) < 40 {
		t.Errorf("%+v", a)
	}
}

func TestPages(t *testing.T) {
	e := newEnv(t)
	resp, body := e.get(e.srv.Client(), e.srv.URL+"/")
	for _, want := range []string{"<h1>Try Building Full-Stack in Claude</h1>", `type="email"`, `href="/terms" target="_blank"`,
		`href="https://nuvolaris.io/privacy" target="_blank"`, "<button>Create</button>", `role="progressbar"`, "Check your email to add Trustant to Claude",
		`href="https://trustant.ai/?buy=developer" target="_blank"`} {
		if !strings.Contains(body, want) {
			t.Errorf("the form lacks %q", want)
		}
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors https://trustant.example;") || !strings.Contains(csp, "font-src 'self'") || resp.Header.Get("Set-Cookie") != "" {
		t.Errorf("headers: %s", csp)
	}
	resp, body = e.get(e.srv.Client(), e.srv.URL+"/terms")
	for _, want := range []string{"test use only", "hacking", "illegal purpose", "without notice", "within one week", "contact you"} {
		if !strings.Contains(body, want) {
			t.Errorf("the terms lack %q", want)
		}
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Error("only the form may be embedded")
	}
	for path, want := range map[string]int{"/static/logo-trustant.png": 200, "/static/InterVariable.woff2": 200, "/static/": 404, "/nothing": 404, "/oauth/authorize": 404} {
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
	dbs["openserverless_subjects"]["bobby1"], stuck = doc{"2-t", true}, true
	if err := clean(context.Background(), "bobby1"); err == nil {
		t.Error("a purge that does nothing is an error")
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
	if err != nil || c.FrameAncestors != "https://trustant.ai https://www.trustant.ai" ||
		c.CleanerURL != "http://trugw-cleaner.openserverless.svc.cluster.local:8080" || c.MailNotify != "info@trustant.ai" || c.MaxPods != 20 || c.appURL("x") != "https://x.try.example.com" {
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
	for k, v := range map[string]string{"IDLE": "1 day", "FRAME_ANCESTORS": "https://a; script-src *"} {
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
	if strings.Contains(string(all), `"pw"`) || strings.Contains(string(all), `"tok"`) {
		t.Error("secrets belong in the Secret")
	}
}
