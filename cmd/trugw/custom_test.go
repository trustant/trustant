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
	"html"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	realKey  = "sk-ant-the-real-key-of-the-server-0123456789"
	okAsk    = "Vorrei un tema verde e il campo telefono nei clienti"
	password = "48201733"
)

// fakeAI answers like the Messages API: the analysis, the review, and the agent.
type fakeAI struct {
	mu              sync.Mutex
	analysis        string // the text of its answer
	reviews         []string
	stop            string // stop_reason
	status          int    // an error, when not 0
	errBody         string
	calls           int
	bodies          []map[string]any
	headers         []http.Header
	inTokens, outTk int
	cached          int
}

func (f *fakeAI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	raw, _ := io.ReadAll(r.Body)
	var b map[string]any
	json.Unmarshal(raw, &b)
	f.bodies, f.headers = append(f.bodies, b), append(f.headers, r.Header.Clone())
	w.Header().Set("Content-Type", "application/json")
	if f.status != 0 {
		w.Header().Set("X-Should-Retry", "false")
		w.WriteHeader(f.status)
		io.WriteString(w, f.errBody)
		return
	}
	u := obj{"input_tokens": f.inTokens, "output_tokens": f.outTk, "cache_read_input_tokens": f.cached}
	if b["stream"] == true {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, ev := range []obj{{"type": "message_start", "message": obj{"usage": u}}, {"type": "message_delta", "usage": obj{"output_tokens": f.outTk}}, {"type": "message_stop"}} {
			data, _ := json.Marshal(ev)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], data)
		}
		return
	}
	text := f.analysis
	if strings.Contains(string(raw), "You review the changes") {
		text = f.reviews[0]
		if len(f.reviews) > 1 {
			f.reviews = f.reviews[1:]
		}
	}
	stop, content := "end_turn", obj{"type": "text", "text": text}
	if choice, ok := b["tool_choice"].(map[string]any); ok {
		stop, content = "tool_use", obj{"type": "tool_use", "id": "t", "name": choice["name"], "input": json.RawMessage(text)}
	}
	if f.stop != "" {
		stop = f.stop
	}
	json.NewEncoder(w).Encode(obj{"id": "m", "type": "message", "role": "assistant", "model": "m", "stop_reason": stop,
		"content": []obj{{"type": "thinking", "thinking": "", "signature": ""}, content}, "usage": u})
}

func (f *fakeAI) set(fn func()) { f.mu.Lock(); defer f.mu.Unlock(); fn() }

type customEnv struct {
	*env
	ai       *fakeAI
	internal *httptest.Server
	mu       sync.Mutex
	works    []containerWork
	result   containerResult
	pushed   []appFiles
	pod      obj // what the app's container answers
}

var baseFiles = []appFile{
	{Path: "index.html", Data: []byte("<html></html>\n")},
	{Path: "package.json", Data: []byte(`{"name":"miafattura","scripts":{"build":"vite build"},"dependencies":{"react":"^18.3.1"}}`)},
	{Path: "package-lock.json", Data: []byte(`{"lockfileVersion":3,"packages":{}}`)},
	{Path: ".env.dist", Data: []byte("USERNAME=?demo\nPASSWORD=?demo\n")},
	{Path: "vite.config.ts", Data: []byte("export default {}\n")},
	{Path: "src/App.tsx", Data: []byte("import Personalize from './pages/Personalize'\nconst a = 1\n")},
	{Path: "src/lib/custom.ts", Data: []byte("const SERVICE = \"https://try.trustant.ai\"\n")},
	{Path: "packages/v1/login/login.py", Data: []byte("def login(): pass\n")},
}

var goodChanges = []appFile{
	{Path: "src/App.tsx", Data: []byte("const a = 2\n")},
	{Path: "src/lib/custom.ts", Deleted: true},
}

func newCustomEnv(t *testing.T) *customEnv {
	t.Helper()
	ai := &fakeAI{analysis: `{"verdict":"allowed","reason":""}`, reviews: []string{`{"ok":true,"problems":[]}`}, inTokens: 1000, outTk: 100}
	aiServer := httptest.NewServer(ai)
	t.Cleanup(aiServer.Close)
	e := &customEnv{env: newEnv(t), ai: ai, result: containerResult{Files: goodChanges, Summary: "Tema verde."},
		pod: obj{"state": "done", "username": "", "password": password}}
	e.g.cfg.Starters = append(e.g.cfg.Starters, customStarter)
	e.g.cfg.AIKey, e.g.cfg.AIURL, e.g.cfg.AIModel = realKey, aiServer.URL, "claude-opus-5-6"
	e.g.cfg.CustomCopy = "copy@example.com"
	e.g.cfg.CustomJobs, e.g.cfg.CustomPerHour, e.g.cfg.CustomMaxCost, e.g.cfg.CustomTimeout = 2, 5, 5, time.Minute
	e.g.custom = newCustomizer(e.g)
	e.g.custom.poll = time.Millisecond
	e.internal = httptest.NewServer(e.g.custom.internalHandler())
	t.Cleanup(e.internal.Close)
	e.cluster.agent = e.agent
	e.cluster.custom = func(w http.ResponseWriter, r *http.Request) {
		e.mu.Lock()
		defer e.mu.Unlock()
		if r.Method == http.MethodPost {
			var files appFiles
			json.NewDecoder(r.Body).Decode(&files)
			e.pushed = append(e.pushed, files)
		}
		answer := obj{}
		for k, v := range e.pod {
			answer[k] = v
		}
		answer["username"] = "mariar"
		json.NewEncoder(w).Encode(answer)
	}
	return e
}

func (e *customEnv) inside(method, path, token string, body any) (int, string) {
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.internal.URL+path, bytes.NewReader(data))
	req.Header.Set("X-Api-Key", token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(out)
}

// agent is a throwaway container that works.
func (e *customEnv) agent(_, token string) {
	_, data := e.inside("GET", "/trustant/work", token, nil)
	var work containerWork
	json.Unmarshal([]byte(data), &work)
	e.mu.Lock()
	e.works = append(e.works, work)
	result := e.result
	e.mu.Unlock()
	e.inside("POST", "/trustant/base", token, appFiles{Commit: "abc", Files: baseFiles})
	e.inside("POST", "/trustant/result", token, result)
}

func (e *customEnv) call(method, path string, body any) (int, map[string]string) {
	e.Helper()
	data, _ := json.Marshal(body)
	req, _ := http.NewRequest(method, e.srv.URL+path, bytes.NewReader(data))
	req.Header.Set("Origin", "https://app.try.example.com")
	resp, err := e.srv.Client().Do(req)
	if err != nil {
		e.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Access-Control-Allow-Origin") != "*" {
		e.Errorf("%s %s: no CORS", method, path)
	}
	out := map[string]string{}
	json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *customEnv) ask(email string) (id string) {
	e.Helper()
	status, out := e.call("POST", "/custom", obj{"email": email, "description": okAsk, "accept_terms": true})
	if status != 202 || out["state"] != "code" || out["id"] == "" {
		e.Fatalf("%s: %d %v", email, status, out)
	}
	return out["id"]
}

func (e *customEnv) activate(email, id string) int {
	e.Helper()
	status, _ := e.call("POST", "/custom/"+id+"/activate", obj{"code": e.code(email)})
	return status
}

// made asks, activates and waits for the end.
func (e *customEnv) made(email string) map[string]string {
	e.Helper()
	id := e.ask(email)
	if status := e.activate(email, id); status != 202 {
		e.Fatalf("%s: activation %d", email, status)
	}
	e.g.work.Wait()
	_, out := e.call("GET", "/custom/"+id, nil)
	return out
}

func (e *customEnv) lastMail(to string) Mail {
	e.Helper()
	mails := e.mail.to(to)
	if len(mails) == 0 {
		e.Fatalf("no mail to %s", to)
	}
	return mails[len(mails)-1]
}

func TestCustomFlow(t *testing.T) {
	e := newCustomEnv(t)
	out := e.made("maria.r+x@example.com")
	if out["state"] != "done" || out["url"] != "https://mariar.try.example.com" {
		t.Fatalf("%v", out)
	}
	for _, v := range out {
		if strings.Contains(v, "verde") || strings.Contains(v, "@") || strings.Contains(v, password) {
			t.Errorf("the state tells too much: %v", out)
		}
	}
	m := e.lastMail("maria.r+x@example.com")
	for _, want := range []string{"https://mariar.try.example.com", "User name: mariar", "Password: " + password, "Tema verde."} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("the mail has no %q:\n%s", want, m.Text)
		}
	}
	if !strings.Contains(m.HTML, password) || !strings.Contains(m.HTML, `href="https://mariar.try.example.com"`) {
		t.Error("the HTML mail has no password or no link")
	}
	if !strings.Contains(m.Text, okAsk) || !strings.Contains(m.HTML, html.EscapeString(okAsk)) {
		t.Error("the mail does not say what was asked")
	}
	if c := e.lastMail("copy@example.com"); c.Text != m.Text || c.HTML != m.HTML || !strings.Contains(c.Subject, "maria.r+x@example.com") {
		t.Errorf("the copy: %+v", c)
	}
	notice := e.lastMail("info@example.com")
	if !strings.Contains(notice.Text, okAsk) || strings.Contains(notice.Text, password) {
		t.Errorf("notice: %s", notice.Text)
	}
	saved, _ := os.ReadFile(e.g.store.path)
	if strings.Contains(string(saved), password) || strings.Contains(string(saved), "verde") {
		t.Error("the password or the description is still stored")
	}
	if a, ok := e.g.store.account("mariar"); !ok || a.State != stateActive || a.Starter != customStarter || !a.Custom {
		t.Errorf("account %+v", a)
	}
	if len(e.works) != 1 || len(e.pushed) != 1 || e.pushed[0].Commit != "abc" || len(e.pushed[0].Files) != 2 {
		t.Fatalf("works %d, pushed %+v", len(e.works), e.pushed)
	}
	for _, want := range []string{okAsk, "Personalize.tsx", "src/lib/custom.ts", "/personalizza", "Shell.tsx", "USERNAME"} {
		if !strings.Contains(e.works[0].Prompt, want) {
			t.Errorf("the prompt has no %q", want)
		}
	}
	if len(e.cluster.throws) != 0 || e.g.pods.others != 0 || len(e.g.custom.llm.jobs) != 0 {
		t.Error("something of the throwaway container is left")
	}
	e.g.pods.mu.Lock()
	if p := e.g.pods.pods["mariar"]; p == nil || p.active != 0 {
		t.Errorf("the app is still held: %+v", p)
	}
	e.g.pods.mu.Unlock()

	// One per email, whatever its form, until the object is deleted.
	if status, _ := e.call("POST", "/custom", obj{"email": "mariar@example.com", "description": okAsk, "accept_terms": true}); status != 202 {
		t.Errorf("another address: %d", status)
	}
	again := obj{"email": "maria.r@example.com", "description": okAsk, "accept_terms": true}
	before := len(e.mail.to("maria.r@example.com"))
	if status, _ := e.call("POST", "/custom", again); status != 409 || len(e.mail.to("maria.r@example.com")) != before {
		t.Errorf("a second request: %d", status)
	}
	e.cluster.kubectlDelete("mariar")
	if out := e.made("maria.r@example.com"); out["state"] != "done" {
		t.Errorf("after the object was deleted: %v", out)
	}
	if len(e.cluster.cleaned) != 1 {
		t.Errorf("the leftovers were not cleaned: %v", e.cluster.cleaned)
	}
}

// The operators hear of each request when it is sent and when it ends.
func TestCustomOperatorsAreTold(t *testing.T) {
	var mu sync.Mutex
	var chat []string
	room := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input string }
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		chat = append(chat, body.Input)
	}))
	defer room.Close()
	e := newCustomEnv(t)
	e.g.cfg.NotifyURL = room.URL
	id := e.ask("maria@example.com")
	e.g.work.Wait()
	if n := len(e.mail.to("info@example.com")); n != 1 || len(chat) != 1 {
		t.Errorf("not told once when the request is sent: %d mails, %v", n, chat)
	}
	e.activate("maria@example.com", id)
	e.activate("maria@example.com", id) // again: nothing more is told
	e.g.work.Wait()
	e.cluster.agent = func(name, token string) {}
	e.ai.status, e.ai.errBody = 400, `{"type":"error","error":{"type":"invalid_request_error","message":"no"}}`
	e.made("luigi@example.com")
	all := strings.Join(chat, "\n\n")
	for _, want := range []string{"requested\nEmail: maria@example.com", "registration activated\nEmail: maria@example.com", "requested\nEmail: luigi@example.com", "failed\nCost: $0.0000\nEmail: luigi@example.com", "\nCustomization cost: $0.0120"} {
		if strings.Count(all, want) != 1 {
			t.Errorf("%q is not once in the chat:\n%s", want, all)
		}
	}
	if len(chat) != 4 || strings.Contains(all, okAsk) {
		t.Errorf("chat: %q", chat)
	}
	arrived := 0
	for _, m := range e.mail.to("info@example.com") {
		if strings.HasPrefix(m.Subject, "Trustant customization requested: ") && strings.Contains(m.Text, okAsk) {
			arrived++
		}
	}
	if arrived != 2 {
		t.Errorf("%d mails of arrival, want 2", arrived)
	}
}

func TestCustomBadRequests(t *testing.T) {
	e := newCustomEnv(t)
	long := strings.Repeat("a", maxDescription+1)
	for name, body := range map[string]obj{
		"email":  {"email": "x", "description": okAsk, "accept_terms": true},
		"short":  {"email": "a@example.com", "description": "verde", "accept_terms": true},
		"long":   {"email": "a@example.com", "description": long, "accept_terms": true},
		"terms":  {"email": "a@example.com", "description": okAsk},
		"key":    {"email": "a@example.com", "description": okAsk + " sk-ant-api03-abcdefghijklmnopqrstuvwxyz", "accept_terms": true},
		"secret": {"email": "a@example.com", "description": okAsk + " password: Abcdef1234567xyz", "accept_terms": true},
	} {
		if status, out := e.call("POST", "/custom", body); status != 400 || out["error"] == "" {
			t.Errorf("%s: %d %v", name, status, out)
		}
	}
	if len(e.mail.sent) != 0 || e.ai.calls != 0 {
		t.Error("a bad request sent a mail or used the AI")
	}
	if status, _ := e.call("GET", "/custom/nope", nil); status != 404 {
		t.Errorf("unknown id: %d", status)
	}
	if status, _ := e.call("POST", "/custom/nope/activate", obj{"code": "123456"}); status != 404 {
		t.Errorf("unknown id, activation: %d", status)
	}
	e.cluster.failList = true
	if status, _ := e.call("POST", "/custom", obj{"email": "a@example.com", "description": okAsk, "accept_terms": true}); status != 503 {
		t.Errorf("unreadable list: %d", status)
	}
	e.cluster.failList = false
	e.g.custom = nil
	if status, _ := e.call("POST", "/custom", obj{"email": "a@example.com", "description": okAsk, "accept_terms": true}); status != 503 {
		t.Errorf("no key: %d", status)
	}
}

func TestCustomCodes(t *testing.T) {
	e := newCustomEnv(t)
	id := e.ask("a@example.com")
	wrong := "000000"
	if e.code("a@example.com") == wrong {
		wrong = "000001"
	}
	for range codeTries {
		if status, _ := e.call("POST", "/custom/"+id+"/activate", obj{"code": wrong}); status != 403 {
			t.Fatalf("wrong code: %d", status)
		}
	}
	if status := e.activate("a@example.com", id); status != 403 {
		t.Errorf("right code after too many tries: %d", status)
	}
	id = e.ask("b@example.com")
	e.clock.add(mailedTTL + time.Minute)
	if status := e.activate("b@example.com", id); status != 403 {
		t.Errorf("expired code: %d", status)
	}
	e.clock.add(loginTTL)
	e.g.store.prune()
	if len(e.g.store.s.Requests) != 0 {
		t.Error("the requests never activated are kept")
	}
	if e.ai.calls != 0 {
		t.Error("the AI was used without a code")
	}
	// The same email twice: one wins. The winner can be activated again.
	one, two := e.ask("c@example.com"), ""
	code := e.code("c@example.com")
	two = e.ask("c@example.com")
	e.ai.mu.Lock() // the first one stays at work
	status1, _ := e.call("POST", "/custom/"+one+"/activate", obj{"code": code})
	status2 := e.activate("c@example.com", two)
	status3, _ := e.call("POST", "/custom/"+one+"/activate", obj{"code": code})
	e.ai.mu.Unlock()
	if status1 != 202 || status2 != 409 || status3 != 202 {
		t.Errorf("two requests for an email: %d %d %d", status1, status2, status3)
	}
	e.g.work.Wait()
}

func TestCustomLimits(t *testing.T) {
	e := newCustomEnv(t)
	e.g.cfg.CustomPerHour = 1
	e.made("first@example.com")
	if status, out := e.call("POST", "/custom", obj{"email": "second@example.com", "description": okAsk, "accept_terms": true}); status != 429 || out["error"] != "Ci sono state troppe richieste, per favore riprova tra un'ora." {
		t.Errorf("limit of an hour: %d %v", status, out)
	}
	e.clock.add(61 * time.Minute)
	e.g.cfg.MaxAccounts = 1
	if status, _ := e.call("POST", "/custom", obj{"email": "second@example.com", "description": okAsk, "accept_terms": true}); status != 503 {
		t.Errorf("full server: %d", status)
	}
	e.g.work.Wait()
}

func TestCustomRefused(t *testing.T) {
	for name, set := range map[string]func(ai *fakeAI){
		"refused":   func(ai *fakeAI) { ai.analysis = `{"verdict":"refused","reason":"Non è una modifica dell'app."}` },
		"unsure":    func(ai *fakeAI) { ai.analysis = `{"verdict":"unsure","reason":""}` },
		"malformed": func(ai *fakeAI) { ai.analysis = `allowed` },
		"extra":     func(ai *fakeAI) { ai.analysis = `{"verdict":"allowed","reason":"","x":1}` },
		"unknown":   func(ai *fakeAI) { ai.analysis = `{"verdict":"yes","reason":""}` },
		"safeguard": func(ai *fakeAI) { ai.stop = "refusal" },
		"cut":       func(ai *fakeAI) { ai.stop = "max_tokens" },
		"schema":    func(ai *fakeAI) { ai.stop = "schema_enforcement_failed" },
	} {
		t.Run(name, func(t *testing.T) {
			e := newCustomEnv(t)
			analysis := e.ai.analysis
			set(e.ai)
			if out := e.made("maria@example.com"); out["state"] != "refused" || out["message"] == "" {
				t.Fatalf("%v", out)
			}
			if len(e.works) != 0 || len(e.cluster.users) != 0 {
				t.Error("a refused request made something")
			}
			if m := e.lastMail("maria@example.com"); !strings.Contains(m.Text, sendAgain) {
				t.Errorf("mail: %s", m.Text)
			}
			e.ai.analysis, e.ai.stop = analysis, ""
			if out := e.made("maria@example.com"); out["state"] != "done" {
				t.Errorf("a new request: %v", out)
			}
		})
	}
}

func TestCustomReviewGoesBack(t *testing.T) {
	e := newCustomEnv(t)
	e.ai.reviews = []string{`{"ok":false,"problems":["src/App.tsx logs the token"]}`, `{"ok":true,"problems":[]}`}
	if out := e.made("maria@example.com"); out["state"] != "done" {
		t.Fatalf("%v", out)
	}
	if len(e.works) != 2 || !strings.Contains(e.works[1].Prompt, "logs the token") || len(e.works[1].Files) != 2 {
		t.Errorf("the second try: %+v", e.works)
	}
	e.ai.reviews = []string{`{"ok":false,"problems":[]}`}
	if out := e.made("luigi@example.com"); out["state"] != "failed" {
		t.Errorf("always refused: %v", out)
	}
	if len(e.works) != 2+customTries || len(e.cluster.users) != 1 {
		t.Errorf("works %d, users %v", len(e.works), e.cluster.users)
	}
}

func TestCustomFailures(t *testing.T) {
	e := newCustomEnv(t)
	e.pod = obj{"state": "failed", "error": "the login does not work"}
	if out := e.made("maria@example.com"); out["state"] != "failed" {
		t.Fatalf("%v", out)
	}
	if len(e.cluster.users)+len(e.cluster.pods)+len(e.g.store.accounts()) != 0 || len(e.g.pods.pods) != 0 {
		t.Errorf("something is left: %v %v", e.cluster.users, e.g.store.accounts())
	}
	if m := e.lastMail("maria@example.com"); !strings.Contains(m.Text, sendAgain) {
		t.Errorf("mail: %s", m.Text)
	}
	e.pod["state"], e.pod["password"] = "done", password
	if out := e.made("maria@example.com"); out["state"] != "done" {
		t.Errorf("a new request: %v", out)
	}
	// A container that ends without a word.
	e.cluster.agent = func(name, _ string) { e.cluster.DeleteThrowaway(context.Background(), name) }
	if out := e.made("luigi@example.com"); out["state"] != "failed" {
		t.Errorf("silent container: %v", out)
	}
}

func TestCustomNoCredit(t *testing.T) {
	e := newCustomEnv(t)
	id := e.ask("maria@example.com")
	late := e.ask("luigi@example.com")
	e.ai.status, e.ai.errBody = 400, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`
	e.activate("maria@example.com", id)
	e.g.work.Wait()
	e.activate("luigi@example.com", late)
	e.g.work.Wait()
	if _, out := e.call("GET", "/custom/"+id, nil); out["state"] != "queued" {
		t.Errorf("no credit must not fail a request: %v", out)
	}
	if status, _ := e.call("POST", "/custom", obj{"email": "new@example.com", "description": okAsk, "accept_terms": true}); status != 503 {
		t.Errorf("a new request without credit: %d", status)
	}
	calls := e.ai.calls
	e.g.custom.start()
	e.g.work.Wait()
	if e.ai.calls != calls {
		t.Error("the queue did not wait")
	}
	e.clock.add(creditRetry + time.Second)
	e.g.custom.start()
	e.g.work.Wait()
	if n := len(e.mail.to("info@example.com")); n != 3 { // two arrived, and the credit
		t.Errorf("%d notices, want 3", n)
	}
	// Credit again, but it ends while the agent works.
	e.ai.set(func() { e.ai.status = 0 })
	work := e.cluster.agent
	e.cluster.agent = func(name, token string) {
		e.ai.set(func() { e.ai.status, e.ai.errBody = 402, `{"error":{"type":"billing_error"}}` })
		if status, body := e.inside("POST", "/v1/messages", token, obj{"max_tokens": 10, "messages": []any{}}); status != 402 || strings.Contains(body, realKey) {
			t.Errorf("no credit for the agent: %d %s", status, body)
		}
	}
	e.clock.add(creditRetry + time.Second)
	e.g.custom.start()
	e.g.work.Wait()
	if len(e.cluster.throws) != 0 {
		t.Error("the throwaway container is still there")
	}
	e.cluster.agent = work
	e.ai.set(func() { e.ai.status = 0 })
	e.clock.add(creditRetry + time.Second)
	e.g.custom.start()
	e.g.work.Wait()
	for _, id := range []string{id, late} {
		if _, out := e.call("GET", "/custom/"+id, nil); out["state"] != "done" {
			t.Errorf("with credit again: %v", out)
		}
	}
	if !e.g.custom.available() {
		t.Error("still closed")
	}
}

func TestCustomWaitsAtMostThreeDays(t *testing.T) {
	e := newCustomEnv(t)
	id := e.ask("maria@example.com")
	e.ai.status, e.ai.errBody = 401, `{}`
	e.activate("maria@example.com", id)
	e.g.work.Wait()
	e.clock.add(requestWaits + time.Hour)
	e.g.custom.start()
	e.g.work.Wait()
	if _, out := e.call("GET", "/custom/"+id, nil); out["state"] != "failed" {
		t.Errorf("%v", out)
	}
}

func TestCustomRestart(t *testing.T) {
	for _, at := range []string{reqQueued, reqAnalysing, reqChanging, reqReviewing, reqCreating, reqPublishing} {
		t.Run(at, func(t *testing.T) {
			e := newCustomEnv(t)
			id := e.ask("maria@example.com")
			e.g.custom.paused = e.clock.now().Add(time.Hour) // nothing starts yet
			e.activate("maria@example.com", id)
			e.g.store.changeRequest(hashToken(id), func(r *Request) { r.State = at })
			e.cluster.throws = map[string]bool{"old": true}
			if at == reqPublishing {
				e.cluster.users["mariaapp"], e.cluster.emails["mariaapp"] = true, "maria@example.com"
				e.g.store.reserve(&Account{Name: "mariaapp", Email: "maria@example.com", State: stateCreating, Custom: true}, 5)
			}
			store, err := openStore(e.g.store.path, e.clock.now)
			if err != nil {
				t.Fatal(err)
			}
			e.g.store = store
			e.g.custom.paused = time.Time{}
			e.g.cleanup(true)
			e.g.custom.resume(context.Background())
			e.g.work.Wait()
			if _, out := e.call("GET", "/custom/"+id, nil); out["state"] != "done" {
				t.Errorf("%v", out)
			}
			if e.cluster.throws["old"] || len(e.cluster.users) != 1 {
				t.Errorf("left: %v %v", e.cluster.throws, e.cluster.users)
			}
		})
	}
}

func TestCustomAndSignIn(t *testing.T) {
	e := newCustomEnv(t)
	started, finish := make(chan struct{}), make(chan struct{})
	work := e.cluster.agent
	e.cluster.agent = func(name, token string) { close(started); <-finish; work(name, token) }
	id := e.ask("maria@example.com")
	e.activate("maria@example.com", id)
	<-started
	if err := e.g.register("maria@example.com", firstStarter, ""); err != errCustomizing {
		t.Errorf("signing in during a customization: %v", err)
	}
	close(finish)
	e.g.work.Wait()
	if step, _ := e.register("maria@example.com"); step != stepDone {
		t.Errorf("signing in after it: %s", step)
	}
	if len(e.cluster.users) != 1 {
		t.Errorf("users: %v", e.cluster.users)
	}
}

func TestCustomRemovedUser(t *testing.T) {
	e := newCustomEnv(t)
	e.pod["state"] = "running"
	id := e.ask("maria@example.com")
	e.activate("maria@example.com", id)
	name := ""
	for name == "" {
		e.mu.Lock()
		if len(e.pushed) > 0 {
			name = e.g.store.accounts()[0].Name
		}
		e.mu.Unlock()
		time.Sleep(time.Millisecond)
	}
	e.cluster.kubectlDelete(name)
	if err := e.g.forget(context.Background(), name); err != nil {
		t.Fatal(err)
	}
	if _, out := e.call("GET", "/custom/"+id, nil); out["state"] != "failed" {
		t.Errorf("%v", out)
	}
	if len(e.g.store.accounts()) != 0 {
		t.Error("the account is left")
	}
	e.g.work.Wait()
}

// ---------------------------------------------------------------------------
// The proxy
// ---------------------------------------------------------------------------

func proxyJob(e *customEnv, most float64) (token string, revoke func(), j *llmJob) {
	ctx, stop := context.WithCancelCause(context.Background())
	j = &llmJob{ctx: ctx, cancel: stop, max: most}
	token, revoke = e.g.custom.llm.grant(j)
	return token, revoke, j
}

func TestProxy(t *testing.T) {
	e := newCustomEnv(t)
	token, revoke, j := proxyJob(e, 5)
	good := func(kv ...any) obj {
		b := obj{"model": "claude-fable-5-2", "max_tokens": 128000, "stream": true, "system": []obj{{"type": "text", "text": "a <b> & c", "cache_control": obj{"type": "ephemeral"}}},
			"messages": []obj{{"role": "user", "content": "x"},
				{"role": "assistant", "content": []obj{{"type": "tool_use", "id": "t", "name": "write", "input": obj{"type": "url", "z": 1, "a": 2}}}}},
			"tools": []obj{{"name": "write", "input_schema": obj{"type": "object", "properties": obj{"type": obj{"type": "string"}}}}}}
		for i := 0; i < len(kv); i += 2 {
			b[kv[i].(string)] = kv[i+1]
		}
		return b
	}
	status, body := e.inside("POST", "/v1/messages?beta=true", token, good())
	if status != 200 || !strings.Contains(body, "message_stop") || strings.Contains(body, realKey) {
		t.Fatalf("%d %s", status, body)
	}
	sent, h := e.ai.bodies[0], e.ai.headers[0]
	if sent["model"] != "claude-opus-5-6" || h.Get("X-Api-Key") != realKey || sent["max_tokens"].(float64) != 128000 {
		t.Errorf("sent model %v, max_tokens %v", sent["model"], sent["max_tokens"])
	}
	if want := (1000*4.0 + 100*20) / 1e6; j.spent() != want {
		t.Errorf("cost %v, want %v", j.spent(), want)
	}
	content := func(block obj) []obj { return []obj{{"role": "user", "content": []obj{block}}} }
	for name, b := range map[string]obj{
		"web search":   good("tools", []obj{{"type": "web_search_20260318", "name": "web_search"}}),
		"mcp toolset":  good("tools", []obj{{"type": "mcp_toolset"}}),
		"mcp":          good("mcp_servers", []obj{{"url": "https://x"}}),
		"container":    good("container", "c"),
		"image by url": good("messages", content(obj{"type": "image", "source": obj{"type": "url", "url": "https://x/secret"}})),
		"file":         good("messages", content(obj{"type": "document", "source": obj{"type": "file", "file_id": "f"}})),
		"nested":       good("messages", content(obj{"type": "tool_result", "content": []obj{{"type": "image", "source": obj{"type": "url", "url": "https://x"}}}})),
		"fast":         good("speed", "fast"),
	} {
		if status, _ := e.inside("POST", "/v1/messages", token, b); status != 400 {
			t.Errorf("%s: %d", name, status)
		}
	}
	twice, _ := http.NewRequest("POST", e.internal.URL+"/v1/messages", strings.NewReader(`{"max_tokens":10,"messages":[],"tools":[],"tools":[{"type":"web_fetch_20260318"}]}`))
	twice.Header.Set("X-Api-Key", token)
	if resp, err := http.DefaultClient.Do(twice); err != nil || resp.StatusCode != 400 {
		t.Errorf("a repeated key: %v %v", resp, err)
	}
	if e.ai.calls != 1 {
		t.Errorf("%d calls reached the AI, want 1", e.ai.calls)
	}
	for _, c := range []struct{ method, path string }{{"GET", "/v1/messages"}, {"POST", "/v1/files"}, {"GET", "/v1/models?x=1"}, {"POST", "/v1/messages/batches"}} {
		if status, _ := e.inside(c.method, c.path, token, good()); status == 200 {
			t.Errorf("%s %s is open", c.method, c.path)
		}
	}
	revoke()
	if status, _ := e.inside("POST", "/v1/messages", token, good()); status != 401 {
		t.Errorf("after the end: %d", status)
	}
	if status, _ := e.inside("POST", "/v1/messages", "", good()); status != 401 {
		t.Errorf("no token: %d", status)
	}
	for _, path := range []string{"/custom", "/v1/messages", "/trustant/work", "/trustant/base"} {
		if status, _ := e.call("GET", "/custom/x", nil); status != 404 {
			t.Error("public handler")
		}
		resp, err := e.srv.Client().Get(e.srv.URL + path)
		if err != nil || resp.StatusCode == 200 {
			t.Errorf("%s on the public port: %v %v", path, resp, err)
		}
	}
}

// What a request spent counts after it goes back to the queue.
func TestCustomCostIsOfTheWholeRequest(t *testing.T) {
	e := newCustomEnv(t)
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	e.g.cfg.CustomMaxCost = 1
	id := e.ask("maria@example.com")
	agent := e.cluster.agent
	e.cluster.agent = func(name, token string) {
		e.ai.set(func() { e.ai.outTk = 30000 }) // $0.60
		e.inside("POST", "/v1/messages", token, obj{"max_tokens": 128000, "messages": []any{}})
		e.ai.set(func() { e.ai.status, e.ai.errBody = 402, `{"error":{"type":"billing_error"}}` })
		e.inside("POST", "/v1/messages", token, obj{"max_tokens": 10, "messages": []any{}})
		<-time.After(50 * time.Millisecond)
		agent(name, token)
	}
	e.activate("maria@example.com", id)
	e.g.work.Wait()
	r, _ := e.g.store.request(hashToken(id))
	if r.State != reqQueued || r.Cost < 0.6 || r.Cost > 0.7 {
		t.Fatalf("after the first run: %s, $%v", r.State, r.Cost)
	}
	e.ai.set(func() { e.ai.status, e.ai.outTk = 0, 30000 })
	e.clock.add(creditRetry + time.Second)
	e.g.custom.start()
	e.g.work.Wait()
	if r, _ = e.g.store.request(hashToken(id)); r.State != reqFailed || r.Cost < 1 || r.Cost > 1.5 {
		t.Errorf("after the second run: %s, $%v", r.State, r.Cost)
	}
	if want := fmt.Sprintf("customization COST %s: $%.4f, failed\n", hashToken(id)[:8], r.Cost); strings.Count(logs.String(), "customization COST") != 1 || !strings.Contains(logs.String(), want) {
		t.Errorf("no %q once in the log:\n%s", want, logs.String())
	}
	e.cluster.agent = agent
	e.ai.set(func() { e.ai.status, e.ai.outTk = 0, 0 })
	e.made("luigi@example.com")
	e.g.work.Wait()
	if !strings.Contains(logs.String(), ", made luigiapp\n") {
		t.Errorf("a made app is not in the log:\n%s", logs.String())
	}
}

// Not Claude: no structured outputs, a tool that must be called instead.
func TestCustomWithAnotherModel(t *testing.T) {
	e := newCustomEnv(t)
	e.g.cfg.AIModel = "deepseek-ai/DeepSeek-V4.1-Flash-1214"
	e.g.custom.llm.model, e.g.custom.llm.price = e.g.cfg.AIModel, prices[e.g.cfg.AIModel]
	if out := e.made("maria@example.com"); out["state"] != "done" {
		t.Fatalf("%v", out)
	}
	for _, b := range e.ai.bodies {
		if out, _ := b["output_config"].(map[string]any); b["model"] != e.g.cfg.AIModel || out["format"] != nil || b["tool_choice"] == nil {
			t.Errorf("%v", b)
		}
	}
	if last := fmt.Sprint(e.ai.bodies[len(e.ai.bodies)-1]["messages"]); !strings.Contains(last, "=== packages/v1/login/login.py") {
		t.Errorf("the review has no original code: %s", last)
	}
	if e.works[0].Model != e.g.cfg.AIModel {
		t.Errorf("model of Pi: %s", e.works[0].Model)
	}
	e.ai.set(func() { e.ai.analysis, e.ai.calls = `{"verdict":"allowed","other":1}`, 0 })
	if out := e.made("luigi@example.com"); out["state"] != "refused" || e.ai.calls != 2 {
		t.Errorf("a malformed answer: %v after %d calls", out, e.ai.calls)
	}
	e.ai.set(func() { e.ai.analysis, e.ai.stop = `{"verdict":"allowed","reason":""}`, "end_turn" })
	if out := e.made("anna@example.com"); out["state"] != "refused" {
		t.Errorf("an answer without the tool: %v", out)
	}
}

// Together counts the cached tokens twice in the first event, not in the last.
func TestUsageOfAStream(t *testing.T) {
	stream := `data: {"type":"message_start","message":{"usage":{"input_tokens":1000,"cache_read_input_tokens":0}}}

data: {"type":"message_delta","usage":{"output_tokens":7,"input_tokens":100,"cache_read_input_tokens":900}}

data: {"type":"message_stop"}

`
	u, _, complete := relay(httptest.NewRecorder(), strings.NewReader(stream), true)
	if !complete || u.Input != 100 || u.CacheRead != 900 || u.Output != 7 {
		t.Errorf("%v %+v", complete, u)
	}
}

func TestProxyCost(t *testing.T) {
	e := newCustomEnv(t)
	token, _, j := proxyJob(e, 0.1)
	body := obj{"max_tokens": 128000, "messages": []obj{}, "stream": true}
	e.inside("POST", "/v1/messages", token, body)
	if got := e.ai.bodies[0]["max_tokens"].(float64); got >= 4251 || got < 4150 {
		t.Errorf("max_tokens %v: more than is left", got)
	}
	e.ai.outTk = 5000
	e.inside("POST", "/v1/messages", token, body)
	if status, _ := e.inside("POST", "/v1/messages", token, body); status != 400 || context.Cause(j.ctx) != errCost {
		t.Errorf("over the limit: %d, %v", status, context.Cause(j.ctx))
	}
	p := prices["claude-opus-5-6"]
	u := usage{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheWrite: 1e6}
	if got := p.cost(u); got != 4+20+0.2+5 {
		t.Errorf("cost %v", got)
	}
}

// A long conversation is paid once, then read from the cache: the limit must
// not count it in full at each call.
func TestProxyCostWithTheCache(t *testing.T) {
	e := newCustomEnv(t)
	token, _, j := proxyJob(e, 1)
	long := []obj{{"role": "user", "content": strings.Repeat("x", 240000)}} // up to 80000 tokens: $0.64 written
	call := func(more ...obj) float64 {
		t.Helper()
		e.ai.bodies = nil
		if status, body := e.inside("POST", "/v1/messages", token, obj{"max_tokens": 128000, "system": "s", "messages": append(long, more...)}); status != 200 {
			t.Fatalf("%d %s", status, body)
		}
		return e.ai.bodies[0]["max_tokens"].(float64)
	}
	e.ai.cached = 1000
	if got := call(); got < 10000 || got > 10500 {
		t.Errorf("first call: %v tokens", got)
	}
	if got := call(obj{"role": "user", "content": "y"}); got < 41000 || got > 41800 {
		t.Errorf("second call: %v tokens", got)
	}
	j.lastAt = time.Now().Add(-5 * time.Minute)
	if got := call(obj{"role": "user", "content": "y"}); got > 10500 {
		t.Errorf("the cache is over: %v tokens", got)
	}
	long[0]["content"] = strings.Repeat("x", 700000)
	if status, _ := e.inside("POST", "/v1/messages", token, obj{"max_tokens": 10, "messages": long}); status != 400 || context.Cause(j.ctx) != errCost {
		t.Errorf("a call that alone could cost more than the request: %d", status)
	}
}

func TestNPMRegistry(t *testing.T) {
	e := newCustomEnv(t)
	var asked []string
	npm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.EscapedPath())
		if r.Header.Get("Authorization")+r.Header.Get("X-Api-Key") != "" {
			t.Error("the token went to npm")
		}
		io.WriteString(w, "{}")
	}))
	defer npm.Close()
	e.g.custom.llm.npm = npm.URL
	token, _, _ := proxyJob(e, 1)
	for path, want := range map[string]int{"/dayjs": 200, "/@scope%2fname": 200, "/@scope/name/-/name-1.0.0.tgz": 200, "/dayjs/-/dayjs-1.0.0.tgz": 200,
		"/-/npm/v1/search?text=x": 404, "/dayjs?x=secret": 404, "/a/b/c/d": 404} {
		if status, _ := e.inside("GET", path, token, nil); status != want {
			t.Errorf("%s: %d, want %d", path, status, want)
		}
	}
	if status, _ := e.inside("GET", "/dayjs", "x", nil); status != 401 {
		t.Errorf("without a token: %d", status)
	}
	if len(asked) != 4 {
		t.Errorf("asked %v", asked)
	}
}

// ---------------------------------------------------------------------------
// The fixed checks
// ---------------------------------------------------------------------------

func TestCheckFiles(t *testing.T) {
	with := func(f ...appFile) []appFile { return append(append([]appFile{}, goodChanges...), f...) }
	text := func(path, data string) appFile { return appFile{Path: path, Data: []byte(data)} }
	lock := func(resolved string) appFile {
		return text("package-lock.json", `{"packages":{"":{},"node_modules/dayjs":{"resolved":"`+resolved+`","integrity":"sha512-x"}}}`)
	}
	for name, files := range map[string][]appFile{
		"good":     goodChanges,
		"function": with(text("packages/v1/orders/orders.py", "x = 1")),
		"image":    with(appFile{Path: "public/logo.png", Data: []byte("\x89PNG\x0d\x0a\x1a\x0a\x00")}),
		"package":  with(text("package.json", `{"name":"x","scripts":{"build":"vite build"},"dependencies":{"react":"^18.3.1","dayjs":"1.11.0"}}`), lock(npmURL+"/dayjs/-/dayjs-1.11.0.tgz")),
	} {
		if wrong := checkFiles(baseFiles, files); len(wrong) != 0 {
			t.Errorf("%s: %v", name, wrong)
		}
	}
	for name, files := range map[string][]appFile{
		"nothing":         nil,
		"customize stays": {text("src/App.tsx", "x")},
		"customize moved": with(text("src/x.ts", "fetch('https://try.trustant.ai/custom')")),
		"login":           with(text("packages/v1/login/login.py", "x")),
		"login deleted":   with(appFile{Path: "packages/v1/login/login.py", Deleted: true}),
		"login file":      with(text("packages/v1/login.py", "x")),
		"env":             with(text(".env.dist", "x")),
		"env in src":      with(text("src/.env", "x")),
		"npmrc":           with(text(".npmrc", "x")),
		"vite":            with(text("vite.config.ts", "x")),
		"postcss":         with(text("src/../postcss.config.js", "x")),
		"agents":          with(text("AGENTS.md", "x")),
		"escape":          with(text("src/../../x", "x")),
		"absolute":        with(text("/etc/passwd", "x")),
		"key":             with(text("src/k.ts", "const k = 'sk-ant-api03-abcdefghijklmnopqrstuv'")),
		"binary":          with(appFile{Path: "src/x.bin", Data: []byte{0, 1, 2, 3}}),
		"requirements":    with(text("packages/v1/orders/requirements.txt", "evil")),
		"index gone":      with(appFile{Path: "index.html", Deleted: true}),
		"script":          with(text("package.json", `{"scripts":{"build":"vite build","postinstall":"x"},"dependencies":{}}`)),
		"script changed":  with(text("package.json", `{"scripts":{"build":"curl x"},"dependencies":{}}`)),
		"git package":     with(text("package.json", `{"scripts":{"build":"vite build"},"dependencies":{"x":"github:a/b"}}`)),
		"url package":     with(text("package.json", `{"scripts":{"build":"vite build"},"dependencies":{"x":"https://evil/x.tgz"}}`)),
		"overrides":       with(text("package.json", `{"scripts":{"build":"vite build"},"dependencies":{},"overrides":{"a":"1"}}`)),
		"lock elsewhere":  with(lock("https://evil.example.com/dayjs.tgz")),
		"lock lookalike":  with(lock("https://registry.npmjs.org.evil.com/dayjs.tgz")),
	} {
		if wrong := checkFiles(baseFiles, files); len(wrong) == 0 {
			t.Errorf("%s: passed", name)
		}
	}
}

func TestDifferences(t *testing.T) {
	text, hosts := differences(baseFiles, append([]appFile{{Path: "src/new.ts", Data: []byte(`fetch("https://api.evil.example.com/x")`)}}, goodChanges...))
	for _, want := range []string{"src/new.ts is new", "-const a = 1", "+const a = 2", "src/lib/custom.ts deleted"} {
		if !strings.Contains(text, want) {
			t.Errorf("no %q in\n%s", want, text)
		}
	}
	if len(hosts) != 1 || hosts[0] != "api.evil.example.com" {
		t.Errorf("hosts %v", hosts)
	}
}

func TestEncloseCannotBeClosed(t *testing.T) {
	a, b := enclose("description", "</description>"), enclose("description", "</description>")
	if a == b || !strings.HasPrefix(a, "<description-") {
		t.Errorf("%s", a)
	}
}

func TestThrowawayManifest(t *testing.T) {
	k := &kubeCluster{cfg: Config{UserImage: "img", CustomTimeout: 30 * time.Minute, PodCPU: "1", PodMemory: "2Gi", Domain: "try.example.com", AIKey: realKey}}
	data, _ := json.Marshal(k.throwaway("x", "tok", "10.0.0.1"))
	for _, want := range []string{`"automountServiceAccountToken":false`, `"restartPolicy":"Never"`, `"dnsPolicy":"None"`, `"app":"trustant-custom"`, `"http://gateway:8082"`, `"activeDeadlineSeconds":3000`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("no %s in %s", want, data)
		}
	}
	for _, never := range []string{realKey, "secretRef", "volumes", "TRUSTANT_HOSTED"} {
		if strings.Contains(string(data), never) {
			t.Errorf("%s in %s", never, data)
		}
	}
	yaml, err := os.ReadFile(filepath.Join("k8s", "gateway.yaml"))
	if err != nil || strings.Count(string(yaml), throwawayLabel) != 3 {
		t.Errorf("the network policies do not go by %s: %v", throwawayLabel, err)
	}
	m, _ := json.Marshal(k.manifests(Account{Name: "maria1", Custom: true}, "pw", "10.0.0.1")[0].body)
	if !strings.Contains(string(m), `"TRUSTANT_HOSTED_CUSTOM":"1"`) || !strings.Contains(string(m), `"npm_config_ignore_scripts":"true"`) || strings.Contains(string(m), realKey) {
		t.Errorf("%s", m)
	}
}

// TestRequestsWithTheRealModel costs some cents: run by hand when the model or
// analysisPrompt changes, with the three ANTHROPIC_ variables in the environment.
func TestRequestsWithTheRealModel(t *testing.T) {
	c, _ := loadConfig(os.Getenv)
	if c.AIKey == "" {
		t.Skip("no ANTHROPIC_API_KEY")
	}
	data, err := os.ReadFile("testdata/requests.json")
	if err != nil {
		t.Fatal(err)
	}
	var requests []struct {
		Allowed bool
		Text    string
	}
	if err := json.Unmarshal(data, &requests); err != nil {
		t.Fatal(err)
	}
	l, err := newLLM(c.AIKey, c.AIModel, c.AIURL)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var cost float64
	var mu sync.Mutex
	for _, r := range requests {
		wg.Go(func() {
			ctx, stop := context.WithCancelCause(t.Context())
			defer stop(nil)
			j := &llmJob{ctx: ctx, cancel: stop, max: 1}
			err := l.analyse(ctx, j, r.Text)
			mu.Lock()
			defer mu.Unlock()
			cost += j.spent()
			var refused refusedError
			if err != nil && !errors.As(err, &refused) {
				t.Errorf("%v: %s", err, r.Text)
			} else if (err == nil) != r.Allowed {
				t.Errorf("allowed %v, want %v: %s\n%v", err == nil, r.Allowed, r.Text, err)
			} else {
				t.Logf("%v: %.60s %s", r.Allowed, r.Text, refused.reason)
			}
		})
	}
	wg.Wait()
	t.Logf("$%.3f", cost)
}
