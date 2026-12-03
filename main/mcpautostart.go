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

// mcpautostart.go makes sure an app is running when an agent starts
// (spec/22-mcpserver.md): the running one, else the last one run, else the most
// recently modified, else a new one. trumcp asks for it once per process.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	autostartApp       = "myapp"
	autostartRepo      = "trustable-ai/trureact"
	autostartTemplates = "trustable-ai/trureact-templates"
	autostartTimeout   = 30 * time.Minute
)

// --- Last app run -------------------------------------------------------------

// The workbench `current` marker cannot tell the last app run: it is removed on
// stop and at every server start.
func lastAppFile() string { return stateDir("last-app") }

func writeLastApp(name string) {
	err := os.MkdirAll(filepath.Dir(lastAppFile()), 0700)
	if err == nil {
		tmp := lastAppFile() + ".tmp"
		if err = os.WriteFile(tmp, []byte(name+"\n"), 0600); err == nil {
			err = os.Rename(tmp, lastAppFile())
		}
	}
	if err != nil {
		log.Printf("Warning: failed to record the last app run: %s", err)
	}
}

func readLastApp() string {
	data, err := os.ReadFile(lastAppFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// forgetLastApp is called when an app is deleted.
func forgetLastApp(name string) {
	if readLastApp() == name {
		os.Remove(lastAppFile())
	}
}

// --- Choice -------------------------------------------------------------------

// workspaceApps maps every app to the time its repository last changed.
func workspaceApps() (map[string]time.Time, error) {
	root := filepath.Join(WorkspaceDir, "workspace")
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	apps := map[string]time.Time{}
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if !e.IsDir() || !namePattern.MatchString(e.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
			dir = filepath.Join(dir, ".git")
			if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
				continue
			}
		}
		var latest time.Time
		for _, p := range []string{"config", "HEAD", "packed-refs", "refs/heads"} {
			filepath.WalkDir(filepath.Join(dir, p), func(_ string, d fs.DirEntry, err error) error {
				if err == nil {
					if info, err := d.Info(); err == nil && info.ModTime().After(latest) {
						latest = info.ModTime()
					}
				}
				return nil
			})
		}
		apps[e.Name()] = latest
	}
	return apps, nil
}

// chooseAutostartApp returns the app to launch, or "" when there is none. It
// never reports "none" on a read error, which would create an app.
func chooseAutostartApp() (string, error) {
	apps, err := workspaceApps()
	if err != nil {
		return "", err
	}
	if last := readLastApp(); last != "" {
		if _, ok := apps[last]; ok {
			return last, nil
		}
	}
	best := ""
	for name, at := range apps {
		if best == "" || at.After(apps[best]) || (at.Equal(apps[best]) && name < best) {
			best = name
		}
	}
	return best, nil
}

// autostartHealthy is a test seam.
var autostartHealthy = func(app string) bool {
	return managedRuntimeHealthyForApp(app, truacpPort, opsdevelPort)
}

func runningApp() string {
	if app, err := readCurrentApp(); err == nil && app != "" && autostartHealthy(app) {
		return app
	}
	return ""
}

type keepRunningKey struct{}

// keepRunningApp reports, for an autostart launch that now holds the lifecycle
// lock, the app somebody else started meanwhile: it must not be replaced.
func keepRunningApp(ctx context.Context) string {
	if ctx.Value(keepRunningKey{}) == nil {
		return ""
	}
	return runningApp()
}

// --- Run ----------------------------------------------------------------------

type autostartState struct {
	State   string `json:"state"` // idle, creating, launching, ready, failed
	App     string `json:"app,omitempty"`
	Message string `json:"message,omitempty"`
	Error   string `json:"error,omitempty"`
}

type autostarter struct {
	mu      sync.Mutex
	running bool
	state   autostartState
}

var mcpAutostart = &autostarter{state: autostartState{State: "idle"}}

func (a *autostarter) snapshot() autostartState {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.state
}

func (a *autostarter) set(s autostartState) {
	a.mu.Lock()
	a.state = s
	a.mu.Unlock()
	log.Printf("MCP autostart: %s %s %s", s.State, s.App, s.Message+s.Error)
}

// start runs in the background, detached from the request: an agent that exits
// must not interrupt a launch. Concurrent calls join the one in progress.
func (a *autostarter) start() autostartState {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running {
		return a.state
	}
	a.running = true
	a.state = autostartState{State: "launching", Message: "choosing the app"}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				a.set(autostartState{State: "failed", Error: fmt.Sprint(r)})
			}
			a.mu.Lock()
			a.running = false
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), autostartTimeout)
		defer cancel()
		a.run(ctx)
	}()
	return a.state
}

func (a *autostarter) run(ctx context.Context) {
	fail := func(app string, err error) {
		a.set(autostartState{State: "failed", App: app, Error: err.Error()})
	}
	// Wait for a launch in progress, then look at what it left running.
	lockRuntimeLifecycle("MCP autostart check")()
	if app := runningApp(); app != "" {
		a.set(autostartState{State: "ready", App: app, Message: "already running"})
		return
	}
	app, err := chooseAutostartApp()
	if err != nil {
		fail("", fmt.Errorf("cannot list the apps: %w", err))
		return
	}
	if app == "" {
		app = autostartApp
		a.set(autostartState{State: "creating", App: app, Message: "creating from " + autostartRepo})
		r, err := callAPI(ctx, nil, http.MethodPost, "/api/repo",
			map[string]any{"name": app, "repo": autostartRepo, "templates": autostartTemplates}, false)
		if err == nil {
			err = apiError(r)
		}
		if err != nil {
			fail(app, fmt.Errorf("cannot create %s: %w", app, err))
			return
		}
	}
	a.set(autostartState{State: "launching", App: app, Message: "launching, it can take a few minutes"})
	r, err := callAPI(context.WithValue(ctx, keepRunningKey{}, true), nil, http.MethodGet, "/api/launch/"+app, nil, false)
	if err == nil {
		err = apiError(r)
	}
	if err != nil {
		fail(app, fmt.Errorf("cannot launch %s: %w", app, err))
		return
	}
	if now, err := readCurrentApp(); err == nil && now != "" {
		app = now // somebody else's launch won
	}
	mcpProxies.maybeSync()
	a.set(autostartState{State: "ready", App: app})
}

// apiError turns a failed API result into an error naming what is missing.
func apiError(r *mcpAPIResult) error {
	if !r.failed() {
		return nil
	}
	var b struct {
		Error      string   `json:"error"`
		MissingEnv []string `json:"missing_env"`
	}
	if json.Unmarshal(r.Body, &b) != nil || b.Error == "" {
		return fmt.Errorf("HTTP %d: %s", r.Status, strings.Trim(string(r.Body), `"`))
	}
	if len(b.MissingEnv) > 0 {
		return fmt.Errorf("%s: %s (resolve them by launching it in the Trustant UI)", b.Error, strings.Join(b.MissingEnv, ", "))
	}
	return errors.New(b.Error)
}

// handleMCPAutostart serves /api/v1/autostart, bearer-authenticated like /mcp:
// POST starts (or joins) it, GET reports it.
func handleMCPAutostart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !validMCPBearer(r) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="trustant"`)
		writeJSONStatus(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid bearer token (see trumcp)"})
		return
	}
	if r.Method == http.MethodGet {
		writeJSONStatus(w, http.StatusOK, mcpAutostart.snapshot())
		return
	}
	mcpBase.Store(requestBaseURL(r)) // the launch needs the host the client uses
	writeJSONStatus(w, http.StatusAccepted, mcpAutostart.start())
}
