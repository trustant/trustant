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
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func customGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@e"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s", args, out)
	}
	return strings.TrimSpace(string(out))
}

// customSeed is an image with one starter; it returns its commit.
func customSeed(t *testing.T, name string) string {
	t.Helper()
	dir, src := t.TempDir(), t.TempDir()
	for path, text := range map[string]string{"package.json": `{"scripts":{"build":"x"}}`, "package-lock.json": "{}", "src/App.tsx": "old\n", "src/custom.ts": "x\n",
		".env.dist": "USERNAME=?demo\nPASSWORD=?demo\n", ".gitignore": "node_modules\nweb/\n"} {
		os.MkdirAll(filepath.Dir(filepath.Join(src, path)), 0755)
		os.WriteFile(filepath.Join(src, path), []byte(text), 0644)
	}
	customGit(t, src, "init", "-q", "-b", "main", ".")
	customGit(t, src, "add", "-A")
	customGit(t, src, "commit", "-q", "-m", "x")
	seed := filepath.Join(dir, name)
	os.MkdirAll(seed, 0755)
	customGit(t, dir, "clone", "-q", "--bare", src, filepath.Join(seed, "repo.git"))
	for _, f := range []string{"package.json", "package-lock.json"} {
		data, _ := os.ReadFile(filepath.Join(src, f))
		os.WriteFile(filepath.Join(seed, f), data, 0644)
	}
	modules := t.TempDir()
	os.MkdirAll(filepath.Join(modules, "node_modules", "react"), 0755)
	os.WriteFile(filepath.Join(modules, "node_modules", ".package-lock.json"), []byte("{}"), 0644)
	if out, err := exec.Command("tar", "-czf", filepath.Join(seed, "node_modules.tgz"), "-C", modules, "node_modules").CombinedOutput(); err != nil {
		t.Fatalf("tar: %s", out)
	}
	saved := starterSeedsDir
	starterSeedsDir = dir
	t.Cleanup(func() { starterSeedsDir = saved })
	return customGit(t, src, "rev-parse", "HEAD")
}

type fakeGateway struct {
	mu     sync.Mutex
	work   customWork
	base   *customFiles
	result *customResult
	order  []string
}

func (f *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer job-token" {
		w.WriteHeader(401)
		return
	}
	f.order = append(f.order, r.URL.Path)
	switch r.URL.Path {
	case "/trustant/work":
		json.NewEncoder(w).Encode(f.work)
	case "/trustant/base":
		json.NewDecoder(r.Body).Decode(&f.base)
	case "/trustant/result":
		json.NewDecoder(r.Body).Decode(&f.result)
	}
}

// customize runs the throwaway container with scripts as pi and npm.
func customize(t *testing.T, pi, npm string, work customWork) (*fakeGateway, string, error) {
	t.Helper()
	bin := t.TempDir()
	for name, body := range map[string]string{"pi": pi, "npm": npm} {
		os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/bash\n"+body+"\n"), 0755)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	t.Setenv("TOP_SECRET", "of-the-server")
	saved := customPiCommand
	customPiCommand = filepath.Join(bin, "pi")
	t.Cleanup(func() { customPiCommand = saved })
	g := &fakeGateway{work: work}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	c := &customizer{url: srv.URL, token: "job-token", dir: t.TempDir(),
		dial: func(string, string, time.Duration) (net.Conn, error) { return nil, errors.New("closed") }}
	return g, c.dir, c.run(context.Background())
}

const piSays = `echo '{"type":"agent_start"}'
echo '{"type":"agent_end","messages":[{"role":"user","content":"x"},{"role":"assistant","stopReason":"stop","content":[{"type":"thinking","thinking":"no"},{"type":"text","text":"Fatto."}]}]}'`

func TestCustomizeRunsPiOnce(t *testing.T) {
	commit := customSeed(t, "mobifatt")
	out := t.TempDir()
	g, dir, err := customize(t, `printf '%s\n' "$@" >`+out+`/args; env >`+out+`/env; cat >`+out+`/stdin
echo new > src/App.tsx; rm src/custom.ts; mkdir -p web node_modules/x packages/v1/a/__pycache__; echo b > web/index.html; echo p > packages/v1/a/a.py
echo c > packages/v1/a/__pycache__/a.pyc; ln -s /etc/passwd src/link; cat src/first.ts > src/second.ts
`+piSays, "exit 0", customWork{Starter: "mobifatt", Model: "claude-opus-5-6", Seconds: 30, Prompt: "Tema verde", Files: []customFile{{Path: "src/first.ts", Data: []byte("1")}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.order, " ") != "/trustant/work /trustant/base /trustant/result" || g.base.Commit != commit || len(g.base.Files) != 6 {
		t.Errorf("order %v, base %+v", g.order, g.base)
	}
	var got []string
	for _, f := range g.result.Files {
		got = append(got, f.Path)
		if f.Deleted != (f.Path == "src/custom.ts") {
			t.Errorf("%s deleted: %v", f.Path, f.Deleted)
		}
	}
	if want := "packages/v1/a/a.py src/App.tsx src/custom.ts src/first.ts src/second.ts"; strings.Join(got, " ") != want {
		t.Errorf("changed %v, want %s", got, want)
	}
	if g.result.Summary != "Fatto." || g.result.Error != "" {
		t.Errorf("result %+v", g.result)
	}
	args, _ := os.ReadFile(filepath.Join(out, "args"))
	for _, want := range []string{"--no-session", "--no-extensions", "claude-opus-5-6", "Customizing an app, unattended", "Tema verde"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("no %q among the arguments", want)
		}
	}
	env, _ := os.ReadFile(filepath.Join(out, "env"))
	if strings.Contains(string(env), "of-the-server") || !strings.Contains(string(env), "ANTHROPIC_API_KEY=job-token") {
		t.Errorf("environment of Pi:\n%s", env)
	}
	npmrc, _ := os.ReadFile(filepath.Join(dir, "home", ".npmrc"))
	if !regexp.MustCompile(`(?m)^//127\.0\.0\.1:\d+/:_authToken=job-token$`).Match(npmrc) || !strings.Contains(string(npmrc), "ignore-scripts=true") {
		t.Errorf(".npmrc:\n%s", npmrc)
	}
}

func TestCustomizeFailures(t *testing.T) {
	customSeed(t, "mobifatt")
	work := customWork{Starter: "mobifatt", Model: "m", Seconds: 1, Prompt: "x"}
	for name, c := range map[string]struct{ pi, npm, want string }{
		"pi fails":   {"echo no money >&2; exit 3", "exit 0", "no money"},
		"pi is mute": {"exit 0", "exit 0", "did not end its work"},
		"pi errs":    {`echo '{"type":"agent_end","messages":[{"role":"assistant","stopReason":"error","errorMessage":"busy"}]}'`, "exit 0", "busy"},
		"too long":   {"sleep 60 & sleep 60", "exit 0", "more than 1s"},
		"build":      {piSays, "echo bad import; exit 1", "bad import"},
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			g, _, err := customize(t, c.pi, c.npm, work)
			if err != nil || g.result == nil || !strings.Contains(g.result.Error, c.want) {
				t.Fatalf("%v %+v", err, g.result)
			}
			if time.Since(start) > 20*time.Second {
				t.Error("the time limit does not hold")
			}
		})
	}
	if _, _, err := customize(t, piSays, "exit 0", customWork{Starter: "other"}); err == nil {
		t.Error("a starter that is not in the image")
	}
}

func TestCustomizeNeedsAClosedNetwork(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	c := &customizer{dial: func(string, string, time.Duration) (net.Conn, error) { a, _ := net.Pipe(); return a, nil }}
	if err := c.closedNetwork(ctx); err == nil {
		t.Error("the agent would run with the internet open")
	}
}

func TestWriteCustomFilesStaysInside(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	os.Symlink(outside, filepath.Join(dir, "link"))
	for _, path := range []string{"../x", "link/x", "/x", "a/../../x", ".git/hooks/pre-commit"} {
		if err := writeCustomFiles(dir, []customFile{{Path: path, Data: []byte("x")}}); err == nil {
			t.Errorf("%s was written", path)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Error("something got out")
	}
}

// hostedCustomEnvTest is a container waiting for its app; login is what the
// deployed login accepts.
func hostedCustomEnvTest(t *testing.T, login func(user, password string) bool) (files customFiles) {
	t.Helper()
	commit := customSeed(t, "mobifatt")
	hostedTestEnv(t)
	hosted.App, hosted.Custom, hosted.Starter = "maria1", true, "trustable-ai/mobifatt"
	mcpCurrent = &mcpCurrentApp{}
	mcpInit.state = mcpInitState{State: "idle"}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Username, Password string }
		json.NewDecoder(r.Body).Decode(&in)
		json.NewEncoder(w).Encode(map[string]bool{"ok": r.URL.Path == "/api/my/v1/login" && login(in.Username, in.Password)})
	}))
	t.Cleanup(api.Close)
	savedSteps, savedState, savedWait := mcpInitSteps, hostedCustom, customLoginWait
	mcpInitSteps = func(_ context.Context, app string, _ func(string)) error {
		root := filepath.Join(WorkbenchDir, app)
		customGit(t, WorkbenchDir, "clone", "-q", filepath.Join(WorkspaceDir, "workspace", app), root)
		cfg, _ := loadWorkspaceConfig()
		dev := cfg.Apps[app].Development
		if dev["USERNAME"] != app || len(dev["PASSWORD"]) != 8 {
			t.Errorf("at the first deploy the credentials are %v", dev)
		}
		return os.WriteFile(filepath.Join(root, ".env"), []byte("OPS_HOST="+api.URL+"\n"), 0600)
	}
	hostedCustom, customLoginWait = &customPublish{state: "waiting"}, time.Millisecond
	t.Cleanup(func() { mcpInitSteps, hostedCustom, customLoginWait = savedSteps, savedState, savedWait })
	return customFiles{Commit: commit, Files: []customFile{{Path: "src/App.tsx", Data: []byte("new\n")}, {Path: "src/custom.ts", Deleted: true}}}
}

func callCustom(t *testing.T, method string, body any) (int, map[string]string) {
	t.Helper()
	data, _ := json.Marshal(body)
	r := httptest.NewRequest(method, "http://pod:8910/custom", strings.NewReader(string(data)))
	r.Header.Set("Authorization", "Bearer "+testMCPToken)
	w := httptest.NewRecorder()
	hostedHandler().ServeHTTP(w, r)
	out := map[string]string{}
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func customEnd(t *testing.T, files customFiles) map[string]string {
	t.Helper()
	if status, out := callCustom(t, http.MethodPost, files); status != 200 {
		t.Fatalf("%d %v", status, out)
	}
	for range 2000 {
		if _, out := callCustom(t, http.MethodGet, nil); out["state"] != "running" {
			return out
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("it does not end")
	return nil
}

func TestHostedCustomPublishes(t *testing.T) {
	want := ""
	files := hostedCustomEnvTest(t, func(user, password string) bool { return user == "maria1" && password != "demo" })
	fakeDeploy(t, goodDeploy)
	if _, err := ensureMCPCurrentApp(context.Background(), func(string, string) {}, func() bool { return true }); !errors.Is(err, errCustomWaiting) {
		t.Fatalf("the starter as it is must never be used: %v", err)
	}
	out := customEnd(t, files)
	if want = out["password"]; out["state"] != "done" || out["username"] != "maria1" || !regexp.MustCompile(`^[1-9]\d{7}$`).MatchString(want) {
		t.Fatalf("%v", out)
	}
	repo := filepath.Join(WorkspaceDir, "workspace", "maria1")
	if customGit(t, repo, "show", "HEAD:src/App.tsx") != "new" || strings.Contains(customGit(t, repo, "ls-tree", "-r", "--name-only", "HEAD"), "custom.ts") {
		t.Error("the repository does not have the changes")
	}
	if customGit(t, repo, "config", "remote.origin.url") != hostedStarterHost+"trustable-ai/mobifatt" {
		t.Error("the origin is not the starter")
	}
	if strings.Contains(customGit(t, repo, "log", "-p"), want) {
		t.Error("the password is in the repository")
	}
	if status, _ := callCustom(t, http.MethodPost, files); status != http.StatusConflict {
		t.Errorf("a second customization: %d", status)
	}
	if again, err := storeCustomLogin(); err != nil || again != want {
		t.Errorf("the password changed: %v", err)
	}
	// After a restart: no password, no second time.
	hostedCustom = &customPublish{state: "waiting"}
	if status, _ := callCustom(t, http.MethodPost, files); status != http.StatusConflict {
		t.Errorf("a customization after a restart: %d", status)
	}
}

func TestHostedCustomFailures(t *testing.T) {
	good := func(user, password string) bool { return password != "demo" }
	for name, c := range map[string]struct {
		login  func(user, password string) bool
		deploy string
		commit string
		want   string
	}{
		"login refuses": {func(string, string) bool { return false }, goodDeploy, "", "refuses the new credentials"},
		"demo works":    {func(string, string) bool { return true }, goodDeploy, "", "still accepts demo"},
		"build":         {good, "build process exited with code 1", "", "build failed"},
		"setup":         {good, "error in /maria1/setup/database\n" + goodDeploy, "", "setup of the data"},
		"other starter": {good, goodDeploy, "0000", "the customized starter is at"},
	} {
		t.Run(name, func(t *testing.T) {
			files := hostedCustomEnvTest(t, c.login)
			fakeDeploy(t, c.deploy)
			if c.commit != "" {
				files.Commit = c.commit
			}
			if out := customEnd(t, files); out["state"] != "failed" || !strings.Contains(out["error"], c.want) || out["password"] != "" {
				t.Errorf("%v", out)
			}
		})
	}
}

func TestHostedCustomIsClosed(t *testing.T) {
	hostedTestEnv(t)
	if status, _ := callCustom(t, http.MethodGet, nil); status != http.StatusNotFound {
		t.Errorf("/custom in an ordinary container: %d", status)
	}
	hosted.Custom = true
	w := httptest.NewRecorder()
	hostedHandler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://pod:8910/custom", nil))
	if w.Code != http.StatusUnauthorized {
		t.Errorf("without the token: %d", w.Code)
	}
}

func TestGatewayAILeavesTheEnvironment(t *testing.T) {
	saved := aiEnv
	t.Cleanup(func() { aiEnv = saved })
	names := []string{"ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_MODEL"}
	for _, n := range names {
		t.Setenv(n, "x")
	}
	captureAIEnv()
	for _, n := range names {
		if v, ok := os.LookupEnv(n); ok {
			t.Errorf("%s is still there: %q", n, v)
		}
	}
}
