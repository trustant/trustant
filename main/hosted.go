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

// hosted.go is the hosted mode (TRUSTANT_HOSTED=1, spec/311-trugw-gateway.md):
// the server runs in the pod of ONE user of the public gateway (trugw). It
// serves only /mcp and /api/v1/init, works on one fixed app, has no kubeconfig
// (the gateway created the OpenServerless user), and publishes with a plain
// `ops ide deploy` to the user's own space.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	hostedEnv         = "TRUSTANT_HOSTED"
	hostedAppEnv      = "TRUSTANT_HOSTED_APP"
	hostedPasswordEnv = "TRUSTANT_HOSTED_PASSWORD"
	hostedTokenEnv    = "TRUSTANT_HOSTED_TOKEN"
	hostedURLEnv      = "TRUSTANT_PUBLIC_URL"
	hostedStarterEnv  = "TRUSTANT_HOSTED_STARTER"
)

// Claude cuts a tool call at 240 s: hosted tools answer before that.
var hostedToolWait = 200 * time.Second

type hostedConfig struct {
	Enabled   bool
	App       string // app name = OpenServerless user
	Password  string // of the OpenServerless user
	Token     string // bearer the gateway uses for this pod
	PublicURL string // https://<user>.<domain>
	Starter   string // owner/repository the app is made from
	Custom    bool   // the app comes customized from the gateway (hostedcustom.go)
}

var hosted hostedConfig

// loadHostedConfig reads the hosted mode settings, which the gateway passes
// from the pod's Secret. Any missing one is fatal: a pod must never fall back
// to the normal, unrestricted mode.
func loadHostedConfig(getenv func(string) string) (hostedConfig, error) {
	if v := strings.TrimSpace(getenv(hostedEnv)); v == "" || v == "0" || v == "false" {
		return hostedConfig{}, nil
	}
	c := hostedConfig{Enabled: true, App: getenv(hostedAppEnv), Password: getenv(hostedPasswordEnv),
		Token: getenv(hostedTokenEnv), PublicURL: strings.TrimRight(getenv(hostedURLEnv), "/"),
		Starter: strings.TrimSpace(getenv(hostedStarterEnv)), Custom: getenv(hostedCustomEnv) == "1"}
	if c.Starter == "" { // a pod made before the choice of the starter
		c.Starter = mcpDefaultStarter
	}
	if !namePattern.MatchString(c.App) {
		return c, fmt.Errorf("%s: invalid app name %q", hostedAppEnv, c.App)
	}
	if c.Password == "" {
		return c, fmt.Errorf("%s is not set", hostedPasswordEnv)
	}
	if !mcpTokenPattern.MatchString(c.Token) {
		return c, fmt.Errorf("%s must be 32-256 characters of [A-Za-z0-9_-]", hostedTokenEnv)
	}
	if u, err := url.Parse(c.PublicURL); err != nil || u.Host == "" {
		return c, fmt.Errorf("%s must be a URL", hostedURLEnv)
	}
	if !repoPattern.MatchString(c.Starter) {
		return c, fmt.Errorf("%s: invalid repository %q", hostedStarterEnv, c.Starter)
	}
	return c, nil
}

// hostedHandler is all a hosted pod serves; everything else is a 404. The
// /api handlers stay reachable in process only (callAPI).
func hostedHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", handleMCP)
	mux.HandleFunc("/api/v1/init", handleMCPInit)
	if hosted.Custom {
		mux.HandleFunc("/custom", handleHostedCustom)
	}
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	return mux
}

// defaultMCPApp is the app init makes sure of: the user's one app in hosted
// mode, mcpapp otherwise.
func defaultMCPApp() string {
	if hosted.Enabled {
		return hosted.App
	}
	return mcpDefaultApp
}

// Test seam.
var hostedStarterHost = "https://github.com/"

// createHostedApp clones the starter of this pod into the workspace. Unlike
// /api/repo it creates no user: the gateway did.
func createHostedApp(ctx context.Context) error {
	if hosted.Custom { // never the starter as it is
		return errCustomWaiting
	}
	dest := filepath.Join(WorkspaceDir, "workspace", hosted.App)
	tmp := dest + ".tmp" // an interrupted clone must not look like an app
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	origin := hostedStarterHost + hosted.Starter
	source := origin
	if seed := filepath.Join(starterSeedsDir, filepath.Base(hosted.Starter), "repo.git"); workspaceRepoExists(seed) {
		source = seed // in the image: no download
	}
	for _, args := range [][]string{{"clone", "--bare", source, tmp}, {"--git-dir", tmp, "remote", "set-url", "origin", origin}} {
		if out, err := gitCommand("", args...).CombinedOutput(); err != nil {
			os.RemoveAll(tmp)
			return fmt.Errorf("cannot clone %s: %s", hosted.Starter, strings.TrimSpace(string(out)))
		}
	}
	return os.Rename(tmp, dest)
}

// storeHostedPassword puts the user's password where generateAppEnvFiles reads it.
func storeHostedPassword() error {
	cfg, err := loadWorkspaceConfig()
	if err != nil {
		return fmt.Errorf("failed to load the configuration: %w", err)
	}
	if cfg.Apps == nil {
		cfg.Apps = map[string]*AppConfig{}
	}
	app := cfg.Apps[hosted.App]
	if app == nil {
		app = &AppConfig{Development: map[string]string{}, Production: map[string]string{}}
		cfg.Apps[hosted.App] = app
	} else if app.Password == hosted.Password {
		return nil
	}
	app.Password = hosted.Password
	return saveWorkspaceConfig(cfg)
}

// publicAppHost is the address users open: the public name in hosted mode,
// where opsHost is only reachable inside the cluster.
func publicAppHost(app string) (string, error) {
	if hosted.Enabled {
		return hosted.PublicURL, nil
	}
	return opsHostFor(app)
}

const hostedRemovalText = "This is a server for testing only: the app, its data and its published page are kept free of charge for 30 days, then removed. " +
	"If the user buys the Developer Kit subscription (€99/year, https://trustant.ai/?buy=developer) with the same email they connected Trustant with, the app is kept, and stays published, as long as the subscription is active; they can also build multiple apps on their machine, use local AI to build them, and package them to publish on their own servers. " +
	"For unlimited apps, the user can get their own local Trustant at https://trustant.ai."

// ---------------------------------------------------------------------------
// Publishing
// ---------------------------------------------------------------------------

var (
	frontendBuildExit = regexp.MustCompile(`build process exited with code (\S+)`)
	setupErrors       = regexp.MustCompile(`(?m)^error in \S+`) // ops ide setup goes on all the same
	uploadErrors      = regexp.MustCompile(`(?m)^\|\s*ERRORS\s*:\s*(\d+)`)
)

// checkPublishOutput finds the failures `ops ide deploy` reports only in its
// output: it ignores the exit code of the frontend build, then uploads the
// previous files.
func checkPublishOutput(out string) error {
	m := frontendBuildExit.FindStringSubmatch(out)
	if m == nil {
		return errors.New("the frontend was not built")
	}
	if m[1] != "0" {
		return fmt.Errorf("the frontend build failed (exit code %s)", m[1])
	}
	if m := uploadErrors.FindStringSubmatch(out); m != nil && m[1] != "0" {
		return fmt.Errorf("%s files were not uploaded", m[1])
	}
	return nil
}

// hostedPublish deploys the functions, builds the frontend and uploads it.
func hostedPublish(ctx context.Context, hooks *apiHooks) (*mcpAPIResult, error) {
	hooks.progress(1, 1, "publishing")
	root := mcpAppRoot()
	out, err := mcpDeploys.loggedIn("MCP publish", func() (string, error) {
		return runOps(ctx, root, mcpDeploys.auth, "ide", "deploy")
	})
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		hooks.output(line)
	}
	if err == nil {
		err = checkPublishOutput(out)
	}
	if err == nil && hosted.Custom && setupErrors.MatchString(out) {
		err = errors.New("the setup of the data failed")
	}
	if err != nil {
		return nil, fmt.Errorf("publishing failed: %v\n%s", err, tailLines(out, 40))
	}
	mcpDeploys.recordAll(root)
	body, err := json.Marshal(map[string]any{"url": hosted.PublicURL})
	return &mcpAPIResult{Status: http.StatusOK, Body: body}, err
}

// hostedPublishResult is what app_publish and publish_status answer.
func hostedPublishResult() *mcp.CallToolResult {
	snap := mcpPublish.snapshot(false)
	out := map[string]any{"app": hosted.App, "state": snap["state"]}
	switch snap["state"] {
	case "done":
		out["url"] = hosted.PublicURL
		out["message"] = "Show the user this link alone on its line, as a large clickable heading: # [Open your app](" + hosted.PublicURL + ")"
	case "running":
		out["message"] = "still publishing: call publish_status for the URL"
	case "failed":
		out["error"] = snap["error"]
	}
	res := structuredResult(out)
	res.IsError = snap["state"] == "failed"
	return res
}

// waitPublish waits for the job to end, at most until the deadline.
func waitPublish(ctx context.Context, deadline <-chan time.Time) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for mcpPublish.runningJob() != "" {
		select {
		case <-tick.C:
		case <-deadline:
			return
		case <-ctx.Done():
			return
		}
	}
}

type mcpDeployArgs struct {
	Start bool `json:"start,omitempty" jsonschema:"start publishing; otherwise only the state is returned"`
}

func registerHostedPublishTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "app_publish",
		Description: "Publish the app: deploys its functions, builds the frontend, puts it online and returns its public URL. " +
			"Anyone with the URL can then open the app. It needs no license, host or password."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ mcpNoArgs) (*mcp.CallToolResult, any, error) {
			deadline := time.After(hostedToolWait) // covers the init too
			if bad := mcpNotReady(ctx); bad != nil {
				return bad, nil, nil
			}
			// Already running: join it.
			if err := mcpPublish.start(hosted.App, "publish", hostedPublish); err != nil {
				log.Printf("app_publish: %s", err)
			}
			waitPublish(ctx, deadline)
			return hostedPublishResult(), nil, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "publish_status", Description: "Outcome of the last app_publish: state (none, running, done, failed) and the public URL or the error."},
		func(context.Context, *mcp.CallToolRequest, mcpNoArgs) (*mcp.CallToolResult, any, error) {
			return hostedPublishResult(), nil, nil
		})

	// The view's Deploy button: it never waits, since a host may cut a view's
	// call short, and a failed deployment is an answer, not a failed call.
	mcp.AddTool(s, &mcp.Tool{Name: "app_deploy", Description: "Start publishing the app, or tell how it is going (for the Deploy button of the workbench view).", Meta: appOnly()},
		func(_ context.Context, _ *mcp.CallToolRequest, a mcpDeployArgs) (*mcp.CallToolResult, any, error) {
			if a.Start {
				if st := mcpInit.snapshot(); st.State != "ready" {
					return mcpError("the app is not ready yet (%s): try again in a moment", st.State), nil, nil
				}
				// Already running: join it.
				if err := mcpPublish.start(hosted.App, "publish", hostedPublish); err != nil {
					log.Printf("app_deploy: %s", err)
				}
			}
			res := hostedPublishResult()
			res.IsError = false
			return res, nil, nil
		})
}
