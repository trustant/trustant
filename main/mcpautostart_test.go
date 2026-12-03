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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// autostartEnv starts with no app at all and a fake repo/launch API.
func autostartEnv(t *testing.T) (calls func() []string, launchReply *string) {
	t.Helper()
	mcpTestEnv(t)
	WorkspaceDir = t.TempDir()
	if err := mcpTokens.set(testMCPToken); err != nil {
		t.Fatal(err)
	}
	os.Remove(getCurrentFile())
	var mu sync.Mutex
	var log []string
	reply := `{"left":1}`
	mux := http.NewServeMux()
	record := func(r *http.Request, extra string) {
		mu.Lock()
		log = append(log, r.Method+" "+r.URL.Path+extra)
		mu.Unlock()
	}
	mux.HandleFunc("/api/repo", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]string
		json.NewDecoder(r.Body).Decode(&b)
		record(r, " "+b["name"]+" "+b["repo"]+" "+b["templates"])
		w.Write([]byte(`{}`))
	})
	mux.HandleFunc("/api/launch/", func(w http.ResponseWriter, r *http.Request) {
		record(r, " "+r.Host)
		w.Write([]byte(reply))
	})
	mcpAPIHandler = mux
	savedHealthy, savedAuto := autostartHealthy, mcpAutostart
	autostartHealthy = func(string) bool { return false }
	mcpAutostart = &autostarter{state: autostartState{State: "idle"}}
	t.Cleanup(func() { autostartHealthy, mcpAutostart = savedHealthy, savedAuto })
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), log...) }, &reply
}

func addRepo(t *testing.T, name string, at time.Time) {
	t.Helper()
	dir := filepath.Join(WorkspaceDir, "workspace", name)
	if err := os.MkdirAll(filepath.Join(dir, "refs", "heads"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"config", "HEAD", "refs/heads/main"} {
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0644)
	}
	for _, f := range []string{"config", "HEAD", "refs/heads/main", "refs/heads"} {
		os.Chtimes(filepath.Join(dir, f), at, at)
	}
}

func runAutostart(t *testing.T) autostartState {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://trustant.example.com/api/v1/autostart", nil)
	req.Header.Set("Authorization", "Bearer "+testMCPToken)
	rec := httptest.NewRecorder()
	handleMCPAutostart(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST: %d %s", rec.Code, rec.Body)
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		mcpAutostart.mu.Lock()
		running, state := mcpAutostart.running, mcpAutostart.state
		mcpAutostart.mu.Unlock()
		mcpProxies.mu.Lock()
		syncing := mcpProxies.syncing
		mcpProxies.mu.Unlock()
		if !running && !syncing {
			return state
		}
	}
	t.Fatal("autostart never finished")
	return autostartState{}
}

func TestAutostartCreatesWhenEmpty(t *testing.T) {
	calls, _ := autostartEnv(t)
	if s := runAutostart(t); s.State != "ready" || s.App != "myapp" {
		t.Fatalf("%+v", s)
	}
	got := calls()
	if len(got) != 2 || got[0] != "POST /api/repo myapp trustable-ai/trureact trustable-ai/trureact-templates" ||
		got[1] != "GET /api/launch/myapp trustant.example.com" {
		t.Fatalf("%v", got)
	}
}

func TestAutostartChoice(t *testing.T) {
	calls, _ := autostartEnv(t)
	now := time.Now()
	addRepo(t, "oldapp", now.Add(-time.Hour))
	addRepo(t, "newapp", now)
	if s := runAutostart(t); s.App != "newapp" {
		t.Fatalf("most recent: %+v", s)
	}
	writeLastApp("oldapp")
	if s, _ := chooseAutostartApp(); s != "oldapp" {
		t.Fatalf("last app: %s", s)
	}
	writeLastApp("goneapp")
	if s, _ := chooseAutostartApp(); s != "newapp" {
		t.Fatalf("missing last app: %s", s)
	}
	for _, c := range calls() {
		if c == "POST /api/repo" {
			t.Fatal("must not create")
		}
	}
	forgetLastApp("other1")
	if readLastApp() != "goneapp" {
		t.Fatal("deleting another app must keep it")
	}
	forgetLastApp("goneapp")
	if readLastApp() != "" {
		t.Fatal("must be forgotten on delete")
	}
}

func TestAutostartKeepsRunningApp(t *testing.T) {
	calls, _ := autostartEnv(t)
	os.WriteFile(getCurrentFile(), []byte("running1"), 0644)
	autostartHealthy = func(app string) bool { return app == "running1" }
	if s := runAutostart(t); s.State != "ready" || s.App != "running1" || len(calls()) != 0 {
		t.Fatalf("%+v %v", s, calls())
	}
}

// An app started between the check and the launch is not replaced.
func TestAutostartDoesNotReplaceALaterLaunch(t *testing.T) {
	autostartEnv(t)
	addRepo(t, "oldapp", time.Now())
	mux := http.NewServeMux()
	mux.HandleFunc("/api/launch/", func(w http.ResponseWriter, r *http.Request) {
		os.WriteFile(getCurrentFile(), []byte("winner"), 0644)
		autostartHealthy = func(string) bool { return true }
		handleLaunch(w, r)
	})
	mcpAPIHandler = mux
	if s := runAutostart(t); s.State != "ready" || s.App != "winner" {
		t.Fatalf("%+v", s)
	}
}

func TestAutostartFailure(t *testing.T) {
	calls, reply := autostartEnv(t)
	addRepo(t, "oneapp", time.Now())
	*reply = `{"error":"Missing required environment variables","missing_env":["FOO"]}`
	s := runAutostart(t)
	if s.State != "failed" || s.App != "oneapp" || len(calls()) != 1 {
		t.Fatalf("%+v %v", s, calls())
	}
	if want := "cannot launch oneapp: Missing required environment variables: FOO (resolve them by launching it in the Trustant UI)"; s.Error != want {
		t.Fatal(s.Error)
	}
}

func TestAutostartJoinsConcurrentCalls(t *testing.T) {
	calls, _ := autostartEnv(t)
	addRepo(t, "oneapp", time.Now())
	unlock := lockRuntimeLifecycle("test") // a launch in progress
	for range 5 {
		mcpAutostart.start()
	}
	if len(calls()) != 0 {
		t.Fatal("must wait for the launch in progress")
	}
	unlock()
	if s := runAutostart(t); s.State != "ready" {
		t.Fatalf("%+v", s)
	}
	if n := len(calls()); n < 1 || n > 2 { // 2: the POST above came after the first run
		t.Fatalf("%v", calls())
	}
}

func TestAutostartNeedsBearer(t *testing.T) {
	autostartEnv(t)
	rec := httptest.NewRecorder()
	handleMCPAutostart(rec, httptest.NewRequest(http.MethodPost, "/api/v1/autostart", nil))
	if rec.Code != http.StatusUnauthorized || mcpAutostart.snapshot().State != "idle" {
		t.Fatal(rec.Code)
	}
	if !publicAuthPath("/api/v1/autostart") {
		t.Fatal("must bypass the session middleware (bearer-authenticated)")
	}
}

func TestAppNameLength(t *testing.T) {
	if !namePattern.MatchString("myapp") || namePattern.MatchString("myap") {
		t.Fatal("names have 5-20 characters")
	}
}
