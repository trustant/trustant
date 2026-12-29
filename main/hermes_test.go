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
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The dashboard checks Host and Origin and treats forwarded headers as a
// relay, so the proxy must look like a local client carrying the token.
func TestHermesProxyRewritesRequest(t *testing.T) {
	var got *http.Request
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Set-Cookie", "hermes=1")
		w.Write([]byte("dashboard"))
	}))
	defer stub.Close()
	old := hermesDashboardAddr
	hermesDashboardAddr = strings.TrimPrefix(stub.URL, "http://")
	defer func() { hermesDashboardAddr = old }()

	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "dashboard.token"), []byte("tok123\n"), 0600); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "http://vite.example.test/api/config?x=1", nil)
	req.Header.Set("Origin", "http://vite.example.test")
	req.Header.Set("X-Forwarded-Prefix", "/evil")
	req.Header.Set("Cookie", authSessionCookie+"=secret")
	req.Header.Set(authCSRFHeader, "csrf")
	req.Header.Set("X-Forwarded-Host", "trustant.example.test")
	req.Header.Set("X-Forwarded-Proto", "https")
	rec := httptest.NewRecorder()
	proxyHermesDashboard(rec, req, "http://trustant.example.test")

	if rec.Code != http.StatusOK || rec.Body.String() != "dashboard" {
		t.Fatalf("proxy = %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Set-Cookie") != "" || rec.Header().Get("X-Frame-Options") != "" ||
		rec.Header().Get("Content-Security-Policy") != "frame-ancestors http://trustant.example.test" {
		t.Fatalf("response headers not stripped: %v", rec.Header())
	}
	if got.URL.Path != "/api/config" || got.URL.RawQuery != "x=1" {
		t.Fatalf("upstream URL = %s", got.URL)
	}
	if got.Host != hermesDashboardAddr || got.Header.Get("Origin") != "http://"+hermesDashboardAddr {
		t.Fatalf("Host = %q Origin = %q", got.Host, got.Header.Get("Origin"))
	}
	if got.Header.Get("Authorization") != "Bearer tok123" || got.Header.Get("X-Hermes-Session-Token") != "tok123" {
		t.Fatalf("token headers = %v", got.Header)
	}
	for _, name := range []string{"Cookie", authCSRFHeader, "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-For", "X-Forwarded-Prefix"} {
		if got.Header.Get(name) != "" {
			t.Fatalf("%s reached Hermes: %q", name, got.Header.Get(name))
		}
	}
}

// Without a token the dashboard's page only shows how to sign in from a terminal.
func TestHermesPageIsSignedInWithoutTheRealToken(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte("<head></head><body>x</body>"))
	}))
	defer stub.Close()
	old := hermesDashboardAddr
	hermesDashboardAddr = strings.TrimPrefix(stub.URL, "http://")
	defer func() { hermesDashboardAddr = old }()
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "dashboard.token"), []byte("tok123"), 0600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	proxyHermesDashboard(rec, httptest.NewRequest(http.MethodGet, "http://vite.example.test/", nil), "http://trustant.example.test")
	body := rec.Body.String()
	if !strings.Contains(body, `window.__HERMES_SESSION_TOKEN__="trustant";`) || !strings.Contains(body, `sessionStorage.setItem("dashboardDeprecatedBannerDismissed","1")`) || strings.Contains(body, "tok123") {
		t.Fatalf("page = %q", body)
	}
}

func TestHermesProxyWhenDashboardIsDown(t *testing.T) {
	old := hermesDashboardAddr
	hermesDashboardAddr = "127.0.0.1:1"
	defer func() { hermesDashboardAddr = old }()
	rec := httptest.NewRecorder()
	proxyHermesDashboard(rec, httptest.NewRequest(http.MethodGet, "http://vite.example.test/", nil), "http://trustant.example.test")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", rec.Code)
	}
	if hermesDashboardRunning() {
		t.Fatal("dashboard reported running")
	}
}

func TestWriteHermesConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	bin := filepath.Join(home, "hermes-agent", ".hermes", "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "calls.log")
	script := "#!/bin/sh\necho \"$HERMES_HOME $*\" >>" + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "hermes"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".env"), []byte("KEEP=1\n"+hermesAPIKeyEnv+"=old\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := &trustantConfig{BaseURL: "https://api.example.test/v1/", APIKey: "sk-secret", Pi: &piConfig{Default: "qwen3"}}
	written, err := writeHermesConfig(cfg)
	if err != nil || !written {
		t.Fatalf("writeHermesConfig = %v, %v", written, err)
	}
	calls, _ := os.ReadFile(log)
	for _, want := range []string{
		home + " config set model.provider custom",
		home + " config set model.base_url https://api.example.test/v1",
		home + " config set model.key_env " + hermesAPIKeyEnv,
		home + " config set model.default qwen3",
	} {
		if !strings.Contains(string(calls), want+"\n") {
			t.Fatalf("missing call %q in:\n%s", want, calls)
		}
	}
	if strings.Contains(string(calls), "sk-secret") {
		t.Fatal("API key passed on the command line")
	}
	env, _ := os.ReadFile(filepath.Join(home, ".env"))
	if string(env) != "KEEP=1\n"+hermesAPIKeyEnv+"=sk-secret\n" {
		t.Fatalf(".env = %q", env)
	}

	// No model chosen: nothing to write, not an error.
	if written, err := writeHermesConfig(&trustantConfig{}); err != nil || written {
		t.Fatalf("no model: %v, %v", written, err)
	}
}

func TestWriteHermesDefaultsOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERMES_HOME", home)
	bin := filepath.Join(home, "hermes-agent", ".hermes", "bin")
	if err := os.MkdirAll(bin, 0755); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "calls.log")
	run := func(script string) (string, error) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "hermes"), []byte("#!/bin/sh\n"+script), 0755); err != nil {
			t.Fatal(err)
		}
		os.Remove(log)
		err := writeHermesDefaults()
		calls, _ := os.ReadFile(log)
		return string(calls), err
	}
	// A failure leaves no marker, so the next start tries again.
	if _, err := run("exit 1\n"); err == nil {
		t.Fatal("a failed config set must be reported")
	}
	ok := "echo \"$*\" >>" + log + "\n"
	want := "config set kanban.dispatch_in_gateway false\n" +
		"config set kanban.notify_in_gateway false\n" +
		"config set auxiliary.background_review.enabled false\n" +
		"config set updates.check false\n"
	if calls, err := run(ok); err != nil || calls != want {
		t.Fatalf("first run = %q, %v", calls, err)
	}
	// Later the user's own choice stands.
	if calls, err := run(ok); err != nil || calls != "" {
		t.Fatalf("second run = %q, %v", calls, err)
	}
}

// fakeHermesInstaller stands in for the upstream install.sh: it logs the stage
// it is asked for, fails the one named in $FAIL_STAGE, and on `complete`
// creates the entry point the server looks for.
const fakeHermesInstaller = `#!/bin/bash
stage=""; while [ $# -gt 0 ]; do [ "$1" = --stage ] && stage="$2"; shift; done
echo "working on $stage"
if [ -f "$HERMES_HOME/fail-$stage" ]; then
  echo '{"ok":false,"stage":"'$stage'","skipped":false,"reason":"boom in '$stage'"}'; exit 1
fi
if [ "$stage" = complete ]; then
  mkdir -p "$HERMES_HOME/hermes-agent/.hermes/bin"
  printf '#!/bin/sh\necho "Hermes ACP check OK"\n' >"$HERMES_HOME/hermes-agent/.hermes/bin/hermes"
  chmod +x "$HERMES_HOME/hermes-agent/.hermes/bin/hermes"
fi
echo '{"ok":true,"stage":"'$stage'","skipped":false}'
`

func waitHermesJob(t *testing.T, j *hermesInstallJob) map[string]interface{} {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if snap := j.snapshot(); !snap["running"].(bool) {
			return snap
		}
	}
	t.Fatal("install job did not finish")
	return nil
}

func hermesStepStates(snap map[string]interface{}) string {
	var states []string
	for _, step := range snap["steps"].([]hermesStep) {
		states = append(states, step.ID+"="+step.State)
	}
	return strings.Join(states, " ")
}

// The install runs the upstream stages one by one, stops at the failed one
// with its reason, and can be retried from there or repeated from the start.
func TestHermesInstallJobStepsRetryAndRepeat(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, fakeHermesInstaller)
	}))
	defer stub.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HERMES_HOME", filepath.Join(home, "data"))
	oldURL, oldStep, oldStart := hermesInstallerURL, hermesRunStep, hermesStartServices
	defer func() { hermesInstallerURL, hermesRunStep, hermesStartServices = oldURL, oldStep, oldStart }()
	hermesInstallerURL = func() string { return stub.URL }
	started := 0
	hermesStartServices = func() error { started++; return nil }
	hermesRunStep = func(j *hermesInstallJob, id string) error {
		if id == "model" { // needs a workspace configuration
			return nil
		}
		return oldStep(j, id)
	}

	if err := os.MkdirAll(hermesHome(), 0700); err != nil {
		t.Fatal(err)
	}
	failMark := filepath.Join(hermesHome(), "fail-venv")
	if err := os.WriteFile(failMark, nil, 0600); err != nil {
		t.Fatal(err)
	}

	job := &hermesInstallJob{}
	if job.start("nonsense") {
		t.Fatal("unknown step accepted")
	}
	if !job.start("") {
		t.Fatal("install did not start")
	}
	snap := waitHermesJob(t, job)
	states := hermesStepStates(snap)
	if !strings.Contains(states, "repository=done venv=error python-deps=pending") {
		t.Fatalf("states after failure: %s", states)
	}
	if snap["error"] != "boom in venv" || hermesBinary() != "" || started != 0 {
		t.Fatalf("failure: error=%v binary=%q started=%d", snap["error"], hermesBinary(), started)
	}

	os.Remove(failMark)
	if !job.start("venv") {
		t.Fatal("retry did not start")
	}
	snap = waitHermesJob(t, job)
	if snap["error"] != "" || snap["percent"] != 100 {
		t.Fatalf("after retry: %v %s log=%v", snap["error"], hermesStepStates(snap), snap["log"])
	}
	if hermesBinary() == "" || started != 1 {
		t.Fatalf("binary=%q started=%d", hermesBinary(), started)
	}
	launcher, err := os.ReadFile(filepath.Join(home, ".local", "bin", "hermes"))
	if err != nil || !strings.Contains(string(launcher), hermesBinary()) {
		t.Fatalf("launcher = %q, %v", launcher, err)
	}
	if !strings.Contains(strings.Join(snap["log"].([]string), "\n"), "working on complete") {
		t.Fatalf("installer output missing from the log: %v", snap["log"])
	}

	// Repeat: every step runs again.
	if !job.start("") {
		t.Fatal("repeat did not start")
	}
	if snap = waitHermesJob(t, job); snap["percent"] != 100 || started != 2 {
		t.Fatalf("repeat: %s started=%d", hermesStepStates(snap), started)
	}
}

func TestHermesSystemdUnitRunsAsTheServerUser(t *testing.T) {
	t.Setenv("HERMES_HOME", "/home/dev/.hermes")
	unit := hermesSystemdUnit("Hermes Agent dashboard", "hermes-gateway.service", "RestartPreventExitStatus=78\n",
		"dev", "/home/dev", "/usr/bin:/bin", hermesDashboardArgs)
	for _, want := range []string{
		"User=dev\n", "After=network-online.target hermes-gateway.service\n",
		"Environment=HERMES_HOME=/home/dev/.hermes\n",
		"Environment=HERMES_DASHBOARD_SESSION_TOKEN=file:/home/dev/.hermes/dashboard.token\n",
		" dashboard --host 127.0.0.1 --port 9119 --no-open\n",
		"Restart=always\n", "RestartPreventExitStatus=78\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(unit, want) {
			t.Fatalf("unit lacks %q:\n%s", want, unit)
		}
	}
}

// The Hermes of the image wins over an on-demand install left in the workspace,
// and there is nothing to install next to it.
func TestHermesOfTheImage(t *testing.T) {
	entry := func(parts ...string) string {
		path := filepath.Join(parts...)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HERMES_HOME", home)
	onDemand := entry(home, "hermes-agent", ".hermes", "bin", "hermes")

	// The variable alone, as on an older image, changes nothing.
	t.Setenv("TRUSTANT_HERMES_ROOT", root)
	if got := hermesBinary(); got != onDemand {
		t.Fatalf("without the image's Hermes: %q", got)
	}
	builtin := entry(root, ".venv", "bin", "hermes")
	if got := hermesBinary(); got != builtin {
		t.Fatalf("hermesBinary = %q, want the image's", got)
	}

	rec := httptest.NewRecorder()
	handleHermesInstall(rec, httptest.NewRequest(http.MethodPost, "/api/hermes/install", nil))
	if rec.Code != http.StatusConflict || hermesJob.snapshot()["running"].(bool) {
		t.Fatalf("install next to the image's Hermes = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	handleHermesStatus(rec, httptest.NewRequest(http.MethodGet, "/api/hermes/status", nil))
	if !strings.Contains(rec.Body.String(), `"builtin":true`) {
		t.Fatalf("status = %s", rec.Body)
	}
}

// After setup.sh builds Hermes in the VM, the units of an on-demand install
// still run the old one: the server must see that and write them again.
func TestHermesUnitRunsTheCurrentHermes(t *testing.T) {
	unit := []byte(hermesSystemdUnit("d", "", "", "u", "/home/u", "/bin", hermesGatewayArgs))
	if !hermesUnitRuns(unit, hermesBinary()) {
		t.Fatal("a unit just rendered runs the current Hermes")
	}
	if hermesUnitRuns(unit, "/home/u/.local/share/trustant/hermes-agent/.venv/bin/hermes") {
		t.Fatal("a unit of another Hermes must not pass")
	}
}
