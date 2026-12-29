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
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The Hermes admin viewer (spec/367-hermes-image.md): the app list shows the
// Hermes dashboard in a frame on vite.<domain>, the ingress of the running app.
// That ingress goes straight to port 5173, past the Trustant session, and Vite
// holds the port while an app runs. So the viewer listens there only while it is
// open, in place of the app, and has its own access key: a one-time ticket,
// given to the session that opens it, buys a cookie. The key dies with the viewer.

const (
	hermesViewTicketParam = "trustant_ticket"
	hermesViewCookie      = "trustant_hermes_view"
	hermesViewTicketTTL   = time.Minute
)

type hermesView struct {
	server         *http.Server
	cancelUpgraded context.CancelFunc // WebSockets outlive server.Close
	origin         string             // vite.<domain>, as the browser sees it
	parent         string             // trustant.<domain>, the only page that may frame it
	secret         string
	mu             sync.Mutex
	tickets        map[string]time.Time // ticket -> expiry
}

var (
	hermesViewMu      sync.Mutex
	hermesViewCurrent *hermesView
	// hermesViewAddr is a var so tests need not take the app's port.
	hermesViewAddr = fmt.Sprintf(":%d", opsdevelPort)
)

func randomHex() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return hex.EncodeToString(data), nil
}

// openHermesView starts the viewer, or reuses the open one, and returns the URL
// for the frame. origin and parent come from the request of the session.
func openHermesView(origin, parent string) (string, error) {
	hermesViewMu.Lock()
	defer hermesViewMu.Unlock()
	view := hermesViewCurrent
	if view == nil || view.origin != origin || view.parent != parent {
		closeHermesViewLocked()
		secret, err := randomHex()
		if err != nil {
			return "", err
		}
		listener, err := net.Listen("tcp", hermesViewAddr)
		if err != nil {
			return "", err
		}
		view = &hermesView{origin: origin, parent: parent, secret: secret, tickets: map[string]time.Time{}}
		ctx, cancel := context.WithCancel(context.Background())
		view.cancelUpgraded = cancel
		view.server = &http.Server{
			Handler: view, ReadHeaderTimeout: 10 * time.Second,
			BaseContext: func(net.Listener) context.Context { return ctx },
		}
		hermesViewCurrent = view
		go view.server.Serve(listener)
		// No longer than a Trustant session.
		opened := view
		time.AfterFunc(defaultAuthSessionTTL, func() {
			hermesViewMu.Lock()
			defer hermesViewMu.Unlock()
			if hermesViewCurrent == opened {
				closeHermesViewLocked()
			}
		})
	}
	ticket, err := randomHex()
	if err != nil {
		return "", err
	}
	view.mu.Lock()
	view.tickets[ticket] = time.Now().Add(hermesViewTicketTTL)
	view.mu.Unlock()
	return origin + "/?" + hermesViewTicketParam + "=" + ticket, nil
}

// closeHermesView gives port 5173 back; a no-op when the viewer is closed.
func closeHermesView() {
	hermesViewMu.Lock()
	defer hermesViewMu.Unlock()
	closeHermesViewLocked()
}

func closeHermesViewLocked() {
	if view := hermesViewCurrent; view != nil {
		hermesViewCurrent = nil
		view.server.Close()
		view.cancelUpgraded()
	}
}

func (v *hermesView) redeem(ticket string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	expiry, ok := v.tickets[ticket]
	delete(v.tickets, ticket)
	return ok && time.Now().Before(expiry)
}

func (v *hermesView) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if ticket := r.URL.Query().Get(hermesViewTicketParam); ticket != "" {
		if !v.redeem(ticket) {
			http.Error(w, "Open the Hermes dashboard from Trustant's app list", http.StatusForbidden)
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: hermesViewCookie, Value: v.secret, Path: "/", HttpOnly: true,
			SameSite: http.SameSiteStrictMode, Secure: strings.HasPrefix(v.origin, "https://"),
		})
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	cookie, err := r.Cookie(hermesViewCookie)
	if err != nil || subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(v.secret)) != 1 {
		http.Error(w, "Open the Hermes dashboard from Trustant's app list", http.StatusForbidden)
		return
	}
	// The apps live on sibling hosts, which SameSite does not keep out: writes
	// and WebSockets must come from the dashboard itself.
	write := r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions
	origin := r.Header.Get("Origin")
	if (write || strings.EqualFold(r.Header.Get("Upgrade"), "websocket") || origin != "") && !strings.EqualFold(origin, v.origin) {
		http.Error(w, "invalid request origin", http.StatusForbidden)
		return
	}
	proxyHermesDashboard(w, r, v.parent)
}

// hermesViewBrowserRequest is r under the name the browser used. A proxy in
// front (trumcp --proxy on the Mac) rewrites Host to trustant.miniops.me and
// says the browser's name in X-Forwarded-Host; a frame on the rewritten name is
// on another site, so its SameSite cookie is never sent back.
func hermesViewBrowserRequest(r *http.Request) *http.Request {
	forwarded := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if !strings.HasPrefix(forwarded, "trustant.") {
		return r
	}
	browser := r.Clone(r.Context())
	browser.Host = forwarded
	return browser
}

// declineHermesSharedMetrics answers "No thanks" to Hermes' question about
// sending usage metrics to Nous, which the dashboard shows above every page
// until it is answered. Only while undecided: what the user chose later in the
// dashboard stays. Through Hermes' own route, which records the answer its way.
func declineHermesSharedMetrics() {
	token := hermesDashboardToken()
	call := func(method, body string) (*http.Response, error) {
		req, err := http.NewRequest(method, "http://"+hermesDashboardAddr+"/api/shared-metrics/consent", strings.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("X-Hermes-Session-Token", token)
		return (&http.Client{Timeout: 5 * time.Second}).Do(req)
	}
	resp, err := call(http.MethodGet, "")
	if err != nil {
		return
	}
	var state struct {
		Decided bool `json:"decided"`
		Managed bool `json:"managed"`
	}
	err = json.NewDecoder(resp.Body).Decode(&state)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || state.Decided || state.Managed {
		return
	}
	if resp, err = call(http.MethodPut, `{"enabled":false,"send":false}`); err != nil {
		log.Printf("Hermes shared metrics: %s", err)
		return
	}
	resp.Body.Close()
}

// handleHermesView serves /api/hermes/view: POST opens the viewer and answers
// the URL for the frame, DELETE closes it. While an app runs POST answers 409
// with "running"; ?stop=1 stops the app first.
func handleHermesView(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodDelete:
		closeHermesView()
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodPost:
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !hermesDashboardRunning() {
		writeJSONError(w, http.StatusServiceUnavailable, "The Hermes admin service is not running.")
		return
	}
	declineHermesSharedMetrics()
	origin, err := browserVisibleDevelopmentURL(hermesViewBrowserRequest(r))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	unlock := lockRuntimeLifecycle("Hermes admin")
	defer unlock()
	hermesViewMu.Lock()
	open := hermesViewCurrent != nil
	hermesViewMu.Unlock()
	if _, err := readPgid(); !open && (err == nil || isPortListening(opsdevelPort)) {
		if r.URL.Query().Get("stop") != "1" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			fmt.Fprintln(w, `{"error":"An app is running","running":true}`)
			return
		}
		terminateLeftoverProcesses("the Hermes admin was opened")
		if err := waitForPortFree(opsdevelPort, 5*time.Second); err != nil {
			writeJSONError(w, http.StatusConflict, err.Error())
			return
		}
	}
	parent := strings.Replace(origin, "://vite.", "://trustant.", 1)
	viewURL, err := openHermesView(origin, parent)
	if err != nil {
		log.Printf("Hermes admin viewer: %s", err)
		writeJSONError(w, http.StatusInternalServerError, "The Hermes admin cannot be opened: "+err.Error())
		return
	}
	writeJSON(w, map[string]string{"url": viewURL})
}
