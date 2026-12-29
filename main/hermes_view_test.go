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
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// startHermesView opens the viewer on a free port in front of a stub dashboard.
func startHermesView(t *testing.T) (base string, openURL func(query string) (int, map[string]any)) {
	t.Helper()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("dashboard")) }))
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	oldDashboard, oldAddr := hermesDashboardAddr, hermesViewAddr
	hermesDashboardAddr, hermesViewAddr = strings.TrimPrefix(stub.URL, "http://"), addr
	t.Setenv("HERMES_HOME", t.TempDir())
	oldWorkbench := WorkbenchDir
	WorkbenchDir = t.TempDir()
	t.Cleanup(func() {
		closeHermesView()
		hermesDashboardAddr, hermesViewAddr, WorkbenchDir = oldDashboard, oldAddr, oldWorkbench
		stub.Close()
	})
	return "http://" + addr, func(query string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		handleHermesView(rec, httptest.NewRequest(http.MethodPost, "http://trustant.example.test:8910/api/hermes/view"+query, nil))
		var data map[string]any
		json.Unmarshal(rec.Body.Bytes(), &data)
		return rec.Code, data
	}
}

func TestHermesViewNeedsATicketAndItsOwnOrigin(t *testing.T) {
	if isPortListening(opsdevelPort) {
		t.Skip("port 5173 is in use")
	}
	base, open := startHermesView(t)
	code, data := open("")
	if code != http.StatusOK {
		t.Fatalf("open = %d %v", code, data)
	}
	viewURL, _ := url.Parse(data["url"].(string))
	if viewURL.Host != "vite.example.test:8910" {
		t.Fatalf("url = %s", viewURL)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, path, cookie, origin, upgrade string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		if cookie != "" {
			req.Header.Set("Cookie", hermesViewCookie+"="+cookie)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if upgrade != "" {
			req.Header.Set("Connection", "Upgrade")
			req.Header.Set("Upgrade", upgrade)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	// The port is reachable without the Trustant session: nothing without a key.
	for _, path := range []string{"/", "/api/config", "/?" + hermesViewTicketParam + "=wrong"} {
		if resp := do(http.MethodGet, path, "wrong", "", ""); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("GET %s without a key = %d", path, resp.StatusCode)
		}
	}
	resp := do(http.MethodGet, viewURL.RequestURI(), "", "", "")
	if resp.StatusCode != http.StatusSeeOther || len(resp.Cookies()) != 1 {
		t.Fatalf("ticket = %d %v", resp.StatusCode, resp.Cookies())
	}
	cookie := resp.Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatalf("cookie = %v", cookie)
	}
	if resp := do(http.MethodGet, viewURL.RequestURI(), "", "", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a ticket works twice: %d", resp.StatusCode)
	}
	own, app := "http://vite.example.test:8910", "http://myapp.example.test:8910"
	for _, c := range []struct {
		method, origin, upgrade string
		want                    int
	}{
		{http.MethodGet, "", "", http.StatusOK},
		{http.MethodPost, own, "", http.StatusOK},
		{http.MethodPost, app, "", http.StatusForbidden},
		{http.MethodPost, "", "", http.StatusForbidden},
		{http.MethodGet, app, "websocket", http.StatusForbidden},
	} {
		if resp := do(c.method, "/api/config", cookie.Value, c.origin, c.upgrade); resp.StatusCode != c.want {
			t.Fatalf("%s origin=%q upgrade=%q = %d, want %d", c.method, c.origin, c.upgrade, resp.StatusCode, c.want)
		}
	}

	// Closing gives the port back, and the old key is worth nothing.
	closed := httptest.NewRecorder()
	handleHermesView(closed, httptest.NewRequest(http.MethodDelete, "http://trustant.example.test/api/hermes/view", nil))
	if conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://")); err == nil {
		conn.Close()
		t.Fatal("still listening after close")
	}
	if code, _ := open(""); code != http.StatusOK {
		t.Fatalf("reopen = %d", code)
	}
	if resp := do(http.MethodGet, "/", cookie.Value, "", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("the key of a closed viewer still works: %d", resp.StatusCode)
	}
}

func TestHermesViewAsksBeforeTakingTheAppsPlace(t *testing.T) {
	_, open := startHermesView(t)
	if err := writePgid(1 << 30); err != nil { // an app is running
		t.Fatal(err)
	}
	if code, data := open(""); code != http.StatusConflict || data["running"] != true {
		t.Fatalf("open with a running app = %d %v", code, data)
	}
}

// reclaimPort kills whoever listens on the port: never this very process.
func TestReclaimPortClosesTheHermesViewer(t *testing.T) {
	base, _ := startHermesView(t)
	if _, err := openHermesView("http://vite.example.test", "http://trustant.example.test"); err != nil {
		t.Fatal(err)
	}
	reclaimPort(opsdevelPort)
	if conn, err := net.Dial("tcp", strings.TrimPrefix(base, "http://")); err == nil {
		conn.Close()
		t.Fatal("viewer still open")
	}
}

// Behind trumcp --proxy the Host is trustant.miniops.me: the frame must be on
// the name the browser used, or its SameSite cookie never comes back.
func TestHermesViewUsesTheBrowsersName(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "http://trustant.miniops.me/api/hermes/view", nil)
	r.Header.Set("X-Forwarded-Host", "trustant.127.0.0.1.nip.io:8910")
	if got, err := browserVisibleDevelopmentURL(hermesViewBrowserRequest(r)); err != nil || got != "http://vite.127.0.0.1.nip.io:8910" {
		t.Fatalf("proxied = %q %v", got, err)
	}
	for _, forwarded := range []string{"", "evil.example.test", "vite.example.test"} {
		r.Header.Set("X-Forwarded-Host", forwarded)
		if got, _ := browserVisibleDevelopmentURL(hermesViewBrowserRequest(r)); got != "http://vite.miniops.me" {
			t.Fatalf("X-Forwarded-Host %q = %q", forwarded, got)
		}
	}
}

// Opening the viewer answers "No thanks" to the usage metrics question, once:
// an answer the user gave is kept.
func TestHermesViewDeclinesSharedMetricsWhileUndecided(t *testing.T) {
	for _, decided := range []bool{false, true} {
		puts := 0
		stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/shared-metrics/consent" || r.Header.Get("Authorization") == "" {
				t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			}
			if r.Method == http.MethodPut {
				puts++
			}
			json.NewEncoder(w).Encode(map[string]bool{"decided": decided})
		}))
		old := hermesDashboardAddr
		hermesDashboardAddr = strings.TrimPrefix(stub.URL, "http://")
		t.Setenv("HERMES_HOME", t.TempDir())
		declineHermesSharedMetrics()
		hermesDashboardAddr = old
		stub.Close()
		if want := map[bool]int{false: 1, true: 0}[decided]; puts != want {
			t.Fatalf("decided=%v: %d answers, want %d", decided, puts, want)
		}
	}
}
