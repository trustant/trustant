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
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Hermes Agent (spec/331-hermes.md): part of the image (spec/367-hermes-image.md),
// installed on demand by hermes_install.go in the VM.
// Its gateway and dashboard are services; TruACP spawns `hermes acp`. This
// file proxies the dashboard for its viewer (hermes_view.go) and writes Hermes' model.

const (
	// hermesAPIKeyEnv is the .env name config.yaml's model.key_env points to,
	// so the key is never on a command line.
	hermesAPIKeyEnv = "TRUSTANT_HERMES_API_KEY"
)

// hermesDashboardAddr is a var so tests can point the proxy at a stub.
var hermesDashboardAddr = "127.0.0.1:9119"

func hermesHome() string {
	if home := strings.TrimSpace(os.Getenv("HERMES_HOME")); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".hermes")
}

// hermesImageBinary is the entry point of the Hermes that ships with Trustant:
// built in the image, or by setup.sh in the VM. Its root is in
// TRUSTANT_HERMES_ROOT (supervisord.ini, run.sh); "" when there is none.
func hermesImageBinary() string {
	root := strings.TrimSpace(os.Getenv("TRUSTANT_HERMES_ROOT"))
	if root == "" {
		return ""
	}
	path := filepath.Join(root, ".venv", "bin", "hermes")
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return path
	}
	return ""
}

// hermesBinary is the entry point to run: the image's Hermes when there is one,
// even if the workspace still holds an older on-demand install, else the one
// inside the checkout that the on-demand install makes under HERMES_HOME; ""
// when Hermes is not installed.
func hermesBinary() string {
	if path := hermesImageBinary(); path != "" {
		return path
	}
	path := filepath.Join(hermesHome(), "hermes-agent", ".hermes", "bin", "hermes")
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return path
	}
	return ""
}

func hermesTokenPath() string { return filepath.Join(hermesHome(), "dashboard.token") }

// hermesDashboardToken reads the token the dashboard service is started with
// (HERMES_DASHBOARD_SESSION_TOKEN=file:<path>); ensureHermesToken creates it.
func hermesDashboardToken() string {
	data, err := os.ReadFile(hermesTokenPath())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func hermesDashboardRunning() bool {
	conn, err := net.DialTimeout("tcp", hermesDashboardAddr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// hermesRelayHeaders are dropped so the dashboard sees a plain local client.
var hermesRelayHeaders = []string{
	"Forwarded", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port",
	"X-Forwarded-Server", "X-Forwarded-Prefix", "X-Real-Ip", "Cf-Connecting-Ip", "Cf-Ray", "True-Client-Ip", "Via",
}

// signInHermesPage tells the dashboard's page that it has a session: without a
// token it only shows how to sign in from a terminal. The value is a
// placeholder, because the proxy puts the real token on every request. It also
// dismisses Hermes' notice that the dashboard is deprecated, as its own Dismiss
// button does: Trustant chose the dashboard, the user cannot act on it.
func signInHermesPage(resp *http.Response) error {
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return nil
	}
	page, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	page = bytes.Replace(page, []byte("</head>"), []byte(`<script>window.__HERMES_SESSION_TOKEN__="trustant";try{sessionStorage.setItem("dashboardDeprecatedBannerDismissed","1")}catch(e){}</script></head>`), 1)
	resp.Body = io.NopCloser(bytes.NewReader(page))
	resp.ContentLength = int64(len(page))
	resp.Header.Set("Content-Length", strconv.Itoa(len(page)))
	return nil
}

// proxyHermesDashboard forwards a request the viewer (hermes_view.go) has
// authorized. The dashboard is bound to loopback and checks Host and Origin, so
// both are rewritten to its own address. Only parent may show it in a frame.
func proxyHermesDashboard(w http.ResponseWriter, r *http.Request, parent string) {
	token := hermesDashboardToken()
	target := &url.URL{Scheme: "http", Host: hermesDashboardAddr}
	proxy := &httputil.ReverseProxy{
		Director: func(req *http.Request) {
			req.URL.Scheme = target.Scheme
			req.URL.Host = target.Host
			req.Host = target.Host
			for _, name := range hermesRelayHeaders {
				req.Header.Del(name)
			}
			req.Header["X-Forwarded-For"] = nil // stop ReverseProxy adding it
			if req.Header.Get("Origin") != "" {
				req.Header.Set("Origin", target.String())
			}
			req.Header.Del("Referer")
			// The viewer's key must not reach Hermes.
			req.Header.Del("Cookie")
			req.Header.Del(authCSRFHeader)
			req.Header.Del("Accept-Encoding") // the page is edited below
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("X-Hermes-Session-Token", token)
				if strings.EqualFold(req.Header.Get("Upgrade"), "websocket") {
					query := req.URL.Query()
					query.Set("token", token)
					req.URL.RawQuery = query.Encode()
				}
			}
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			resp.Header.Del("X-Frame-Options")
			resp.Header.Add("Content-Security-Policy", "frame-ancestors "+parent)
			return signInHermesPage(resp)
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "Hermes admin is not running", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(w, r)
}

// writeHermesConfig points Hermes at the provider and model chosen in
// Configure, through Hermes' own `config set` so the rest of config.yaml is
// kept. A missing Hermes is not an error: written reports whether it was done.
func writeHermesConfig(cfg *trustantConfig) (written bool, err error) {
	bin := hermesBinary()
	model := piDefaultModel(cfg)
	if bin == "" || model == "" {
		return false, nil
	}
	apiKey := strings.TrimSpace(cfg.APIKey)
	if apiKey == "" {
		apiKey = "dummy"
	}
	hermesConfigMu.Lock()
	defer hermesConfigMu.Unlock()
	if err := upsertEnvFileValue(filepath.Join(hermesHome(), ".env"), hermesAPIKeyEnv, apiKey); err != nil {
		return false, err
	}
	for _, kv := range [][2]string{
		{"model.provider", "custom"},
		{"model.base_url", piBaseURL(cfg)},
		{"model.key_env", hermesAPIKeyEnv},
		{"model.default", model},
	} {
		if err := hermesConfigSet(bin, kv[0], kv[1]); err != nil {
			return false, err
		}
	}
	return true, nil
}

// hermesConfigMu serializes the `hermes` commands that rewrite config.yaml: each
// reads the whole file and writes it back.
var hermesConfigMu sync.Mutex

func hermesConfigSet(bin, key, value string) error {
	cmd := exec.Command(bin, "config", "set", key, value)
	cmd.Env = append(os.Environ(), "HERMES_HOME="+hermesHome())
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("hermes config set %s: %v: %s", key, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// hermesDefaults are the Hermes features Trustant turns off: the kanban board's
// background jobs, the review of every conversation (it spends the user's
// tokens) and the update check (Trustant pins the version).
var hermesDefaults = []string{
	"kanban.dispatch_in_gateway",
	"kanban.notify_in_gateway",
	"auxiliary.background_review.enabled",
	"updates.check",
}

// writeHermesDefaults applies hermesDefaults once per HERMES_HOME, before the
// services first start. The marker keeps what the user turns on again later.
func writeHermesDefaults() error {
	marker := filepath.Join(hermesHome(), ".trustant-defaults")
	hermesConfigMu.Lock()
	defer hermesConfigMu.Unlock()
	if _, err := os.Stat(marker); err == nil {
		return nil
	}
	bin := hermesBinary()
	for _, key := range hermesDefaults {
		if err := hermesConfigSet(bin, key, "false"); err != nil {
			return err
		}
	}
	return os.WriteFile(marker, nil, 0600)
}

// upsertEnvFileValue sets NAME=value in a dotenv file, keeping the other lines.
func upsertEnvFileValue(path, name, value string) error {
	var lines []string
	if data, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), name+"=") {
				lines = append(lines, line)
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	lines = append(lines, name+"="+value)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
