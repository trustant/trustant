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

// hostedcustom.go is the container's part of a customization
// (spec/392-custom-request.md; the gateway's is cmd/trugw/custom.go). Two
// containers of the same image, in this order:
//   - the throwaway one (TRUSTANT_CUSTOMIZE=1) has no credentials and no network
//     but the gateway. It takes the work from there, runs Pi once on a copy of the
//     starter, and gives back the changed files;
//   - the app's own (TRUSTANT_HOSTED_CUSTOM=1) gets those files, reviewed, makes the
//     credentials, publishes, and tries the login.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	hostedCustomEnv   = "TRUSTANT_HOSTED_CUSTOM"
	customizeEnv      = "TRUSTANT_CUSTOMIZE"
	customizeURLEnv   = "TRUSTANT_CUSTOMIZE_URL"
	customizeTokenEnv = "TRUSTANT_CUSTOMIZE_TOKEN"

	customBuildTimeout = 5 * time.Minute
	customMaxFiles     = 48 << 20 // bytes the gateway may send
)

//go:embed custom-instructions.md
var customInstructionsMd string

// customFile, customFiles, customWork and customResult are the same as
// appFile, appFiles, containerWork and containerResult of the gateway.
type customFile struct {
	Path    string `json:"path"`
	Data    []byte `json:"data,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

type customFiles struct {
	Commit string       `json:"commit"`
	Files  []customFile `json:"files"`
}

type customWork struct {
	Starter string       `json:"starter"`
	Model   string       `json:"model"`
	Seconds int          `json:"seconds"`
	Prompt  string       `json:"prompt"`
	Files   []customFile `json:"files,omitempty"`
}

type customResult struct {
	Files   []customFile `json:"files"`
	Summary string       `json:"summary"`
	Error   string       `json:"error,omitempty"`
}

// writeCustomFiles puts the files in a checkout: os.Root keeps every path, and
// every link on its way, inside it.
func writeCustomFiles(dir string, files []customFile) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, f := range files {
		name := filepath.FromSlash(f.Path)
		if name == ".git" || strings.HasPrefix(name, ".git"+string(filepath.Separator)) {
			return fmt.Errorf("%s is not a file of the app", f.Path)
		}
		if f.Deleted {
			if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return err
		}
		if err := root.WriteFile(name, f.Data, 0644); err != nil {
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// The throwaway container
// ---------------------------------------------------------------------------

// What a build or a check leaves behind, which is not a file of the app.
var customLeftovers = []string{".git", "node_modules", "web", "dist", ".ops", ".trustant", "__pycache__", ".vite"}

func readCustomFiles(dir string) (map[string][]byte, error) {
	files := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			if top := !strings.Contains(rel, string(filepath.Separator)); rel != "." && slices.Contains(customLeftovers, d.Name()) &&
				(top || d.Name() == "__pycache__" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() { // a link would bring out something else
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	return files, err
}

func changedCustomFiles(before, after map[string][]byte) []customFile {
	files := []customFile{}
	for path, data := range after {
		if old, had := before[path]; !had || !bytes.Equal(old, data) {
			files = append(files, customFile{Path: path, Data: data})
		}
	}
	for path := range before {
		if _, still := after[path]; !still {
			files = append(files, customFile{Path: path, Deleted: true})
		}
	}
	slices.SortFunc(files, func(a, b customFile) int { return strings.Compare(a.Path, b.Path) })
	return files
}

type customizer struct {
	url, token string
	dir        string // everything of this run is in it
	dial       func(network, address string, timeout time.Duration) (net.Conn, error)
}

// runCustomize is all the process does in the throwaway container.
func runCustomize(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "customize-")
	if err != nil {
		return err
	}
	c := &customizer{url: os.Getenv(customizeURLEnv), token: os.Getenv(customizeTokenEnv), dir: dir, dial: net.DialTimeout}
	return c.run(ctx)
}

func (c *customizer) call(ctx context.Context, method, path string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	for try := 0; ; try++ { // the network policy can open some seconds after the start
		err = func() error {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, method, c.url+path, bytes.NewReader(data))
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+c.token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 300 {
				return fmt.Errorf("the gateway answered HTTP %d to %s", resp.StatusCode, path)
			}
			if out == nil {
				return nil
			}
			return json.NewDecoder(resp.Body).Decode(out)
		}()
		if err == nil || try == 20 || ctx.Err() != nil {
			return err
		}
		log.Printf("customize: %s", err)
		select {
		case <-time.After(3 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *customizer) run(ctx context.Context) error {
	var work customWork
	if err := c.call(ctx, http.MethodGet, "/trustant/work", nil, &work); err != nil {
		return err
	}
	if !namePattern.MatchString(work.Starter) {
		return fmt.Errorf("invalid starter %q", work.Starter)
	}
	seed := filepath.Join(starterSeedsDir, work.Starter, "repo.git")
	root := filepath.Join(c.dir, work.Starter)
	if out, err := exec.Command("git", "clone", "--quiet", seed, root).CombinedOutput(); err != nil {
		return fmt.Errorf("%s is not in the image: %s", work.Starter, strings.TrimSpace(string(out)))
	}
	head, err := exec.Command("git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return err
	}
	before, err := readCustomFiles(root)
	if err != nil {
		return err
	}
	// Sent before the agent starts: the gateway compares with it.
	if err := c.call(ctx, http.MethodPost, "/trustant/base", customFiles{Commit: strings.TrimSpace(string(head)), Files: changedCustomFiles(nil, before)}, nil); err != nil {
		return err
	}
	if err := unpackStarterModules(root); err != nil {
		return fmt.Errorf("the dependencies of %s: %w", work.Starter, err)
	}
	if err := writeCustomFiles(root, work.Files); err != nil {
		return err
	}
	if err := c.closedNetwork(ctx); err != nil {
		return err
	}
	env, err := c.agentEnv(work.Model)
	if err != nil {
		return err
	}
	var result customResult
	result.Summary, err = c.runPi(ctx, root, env, work)
	if err != nil {
		log.Printf("customize: %s", err)
		result.Error = err.Error()
	} else if out, err := runGroup(ctx, customBuildTimeout, root, env, nil, "npm", "run", "build"); err != nil {
		log.Printf("customize: the build failed: %s", err)
		result.Error = "npm run build fails:\n" + tailLines(out, 40)
	}
	after, err := readCustomFiles(root)
	if err != nil {
		return err
	}
	result.Files = changedCustomFiles(before, after)
	log.Printf("customize: %d files changed", len(result.Files))
	return c.call(ctx, http.MethodPost, "/trustant/result", result, nil)
}

// closedNetwork waits until the network policy holds: a container can be open
// for some seconds after its start. Without it the agent does not run.
func (c *customizer) closedNetwork(ctx context.Context) error {
	for range 30 {
		open := ""
		for _, address := range []string{"1.1.1.1:443", "8.8.8.8:53"} {
			if conn, err := c.dial("tcp", address, 2*time.Second); err == nil {
				conn.Close()
				open = address
			}
		}
		if open == "" {
			return nil
		}
		log.Printf("customize: %s can still be reached", open)
		select {
		case <-time.After(2 * time.Second):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return errors.New("the network of this container is open: the agent was not started")
}

// agentEnv is all the environment of the agent and of the build. The token is the
// key of the AI for Pi, and opens the npm registry of the gateway.
func (c *customizer) agentEnv(model string) ([]string, error) {
	home, agent := filepath.Join(c.dir, "home"), filepath.Join(c.dir, "agent")
	for _, d := range []string{home, agent} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return nil, err
		}
	}
	provider := map[string]any{"baseUrl": c.url}
	if !strings.HasPrefix(model, "claude-") { // Pi knows only those of Anthropic
		provider["models"] = []any{map[string]any{"id": model, "name": model, "api": "anthropic-messages", "reasoning": true, "input": []string{"text"},
			"contextWindow": 1000000, "maxTokens": 64000,
			"compat": map[string]any{"forceAdaptiveThinking": true, "allowEmptySignature": true, "supportsEagerToolInputStreaming": false}}}
	}
	models, _ := json.Marshal(map[string]any{"providers": map[string]any{"anthropic": provider}})
	_, host, _ := strings.Cut(c.url, ":")
	for path, text := range map[string]string{
		filepath.Join(agent, "models.json"):   string(models),
		filepath.Join(agent, "settings.json"): `{"extensions":["-builtin:mcp","-builtin:codemode"]}`,
		filepath.Join(home, ".npmrc"):         "registry=" + c.url + "/\n" + host + "/:_authToken=" + c.token + "\nignore-scripts=true\naudit=false\nfund=false\nupdate-notifier=false\n",
	} {
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			return nil, err
		}
	}
	return []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LANG=C.UTF-8", "TMPDIR=" + os.TempDir(),
		"PI_CODING_AGENT_DIR=" + agent, "PI_SKIP_VERSION_CHECK=1", "PI_OFFLINE=1", "ANTHROPIC_API_KEY=" + c.token}, nil
}

// Test seam.
var customPiCommand = "pi"

// runPi runs the agent once and returns its last words.
func (c *customizer) runPi(ctx context.Context, root string, env []string, work customWork) (summary string, err error) {
	var last struct {
		Role, StopReason, ErrorMessage string
		Content                        json.RawMessage
	}
	each := func(line []byte) {
		var ev struct {
			Type     string
			Messages []json.RawMessage
		}
		if json.Unmarshal(line, &ev) != nil || ev.Type != "agent_end" || len(ev.Messages) == 0 {
			return
		}
		json.Unmarshal(ev.Messages[len(ev.Messages)-1], &last)
	}
	limit := time.Duration(work.Seconds) * time.Second
	out, err := runGroup(ctx, limit, root, env, each, customPiCommand, "--print", "--mode", "json", "--no-session", "--no-extensions", "--no-skills",
		"--provider", "anthropic", "--model", work.Model, "--append-system-prompt", customInstructionsMd, work.Prompt)
	if err != nil {
		return "", fmt.Errorf("the agent ended badly: %w\n%s", err, tailLines(out, 10))
	}
	if last.Role != "assistant" || last.StopReason == "error" || last.StopReason == "aborted" {
		return "", fmt.Errorf("the agent did not end its work: %s %s", last.StopReason, last.ErrorMessage)
	}
	var blocks []struct{ Type, Text string }
	json.Unmarshal(last.Content, &blocks)
	for _, b := range blocks {
		if b.Type == "text" {
			summary += b.Text + "\n"
		}
	}
	return strings.TrimSpace(summary), nil
}

// runGroup runs a command in its own process group, all of which ends with it or
// at the limit. Lines of its output go to each, or are returned with the errors.
func runGroup(ctx context.Context, limit time.Duration, dir string, env []string, each func(line []byte), name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, limit, fmt.Errorf("it took more than %s", limit))
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env = dir, env // no stdin: Pi would wait for it
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	var text bytes.Buffer
	cmd.Stderr = &text
	reading := make(chan struct{})
	if each == nil {
		cmd.Stdout = &text
		close(reading)
	} else {
		pr, pw := io.Pipe()
		cmd.Stdout = pw
		defer func() { pw.Close(); <-reading }()
		go func() {
			defer close(reading)
			lines := bufio.NewReaderSize(pr, 1<<20)
			for {
				line, err := lines.ReadBytes('\n')
				each(line)
				if err != nil {
					return
				}
			}
		}()
	}
	err := cmd.Run()
	if cmd.Process != nil {
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) // what it left running
	}
	if cause := context.Cause(ctx); err != nil && cause != nil {
		err = cause
	}
	return text.String(), err
}

// ---------------------------------------------------------------------------
// The app's container
// ---------------------------------------------------------------------------

// customPublish is the one customization of this container, in memory: after a
// restart the gateway finds "waiting" and gives up, unless the app was done.
type customPublish struct {
	mu                 sync.Mutex
	state              string // waiting, running, done, failed
	err                string
	username, password string
}

var hostedCustom = &customPublish{state: "waiting"}

var errCustomWaiting = errors.New("the customized app has not arrived yet")

// handleHostedCustom: POST gives the reviewed files, GET tells how it goes. Only
// the gateway has the token.
func handleHostedCustom(w http.ResponseWriter, r *http.Request) {
	if !validMCPBearer(r) {
		writeJSONStatus(w, http.StatusUnauthorized, map[string]any{"error": "missing or invalid bearer token"})
		return
	}
	c := hostedCustom
	switch r.Method {
	case http.MethodPost:
		var files customFiles
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, customMaxFiles)).Decode(&files); err != nil {
			writeJSONStatus(w, http.StatusBadRequest, map[string]any{"error": "the files could not be read"})
			return
		}
		c.mu.Lock()
		if c.state != "waiting" || mcpAppExists(hosted.App) {
			c.mu.Unlock()
			writeJSONStatus(w, http.StatusConflict, map[string]any{"error": "the app is there already"})
			return
		}
		c.state = "running"
		c.mu.Unlock()
		go c.run(files)
	case http.MethodGet:
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	writeJSONStatus(w, http.StatusOK, map[string]any{"state": c.state, "error": c.err, "username": c.username, "password": c.password})
}

func (c *customPublish) run(files customFiles) {
	ctx, cancel := context.WithTimeout(context.Background(), mcpInitTimeout)
	defer cancel()
	password, err := publishCustom(ctx, files)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		log.Printf("customized app: %s", err)
		c.state, c.err = "failed", err.Error()
		return
	}
	log.Print("customized app: published")
	c.state, c.username, c.password = "done", hosted.App, password
}

func publishCustom(ctx context.Context, files customFiles) (password string, err error) {
	// The variables before the app: its first deploy already has them.
	if password, err = storeCustomLogin(); err != nil {
		return "", err
	}
	if err := createCustomApp(files); err != nil {
		return "", err
	}
	mcpInit.start()
	for {
		if err := mcpInit.ready(ctx); err == nil {
			break
		} else if mcpInit.snapshot().State == "failed" || ctx.Err() != nil {
			return "", err
		}
	}
	if err := mcpPublish.start(hosted.App, "publish", hostedPublish); err != nil {
		return "", err
	}
	waitPublish(ctx, nil)
	snap := mcpPublish.snapshot(false)
	if snap["state"] != "done" {
		return "", fmt.Errorf("%v", snap["error"])
	}
	return password, tryCustomLogin(ctx, hosted.App, password)
}

// createCustomApp makes the app's repository: the starter in the image, which must be
// the one that was customized, and a commit with the files.
func createCustomApp(files customFiles) error {
	dest := filepath.Join(WorkspaceDir, "workspace", hosted.App)
	tmp, work := dest+".tmp", dest+".work"
	defer os.RemoveAll(work)
	for _, d := range []string{tmp, work} {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	git := func(args ...string) (string, error) {
		out, err := gitCommand("", args...).CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(string(out)))
		}
		return strings.TrimSpace(string(out)), nil
	}
	if _, err := git("clone", "--quiet", "--bare", filepath.Join(starterSeedsDir, filepath.Base(hosted.Starter), "repo.git"), tmp); err != nil {
		return err
	}
	if head, err := git("--git-dir", tmp, "rev-parse", "HEAD"); err != nil || head != files.Commit {
		return fmt.Errorf("the customized starter is at %s, this one at %s", files.Commit, head)
	}
	if _, err := git("clone", "--quiet", tmp, work); err != nil {
		return err
	}
	if err := writeCustomFiles(work, files.Files); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"-C", work, "add", "--all", "--force"},
		{"-C", work, "-c", "user.name=Trustant", "-c", "user.email=trustant@localhost", "commit", "--quiet", "--no-verify", "-m", "Customized by Trustant"},
		{"-C", work, "push", "--quiet", "origin", "HEAD"},
		{"--git-dir", tmp, "remote", "set-url", "origin", hostedStarterHost + hosted.Starter},
	} {
		if _, err := git(args...); err != nil {
			return err
		}
	}
	return os.Rename(tmp, dest)
}

// storeCustomLogin gives the app its USERNAME and PASSWORD, in the configuration
// that .env is made from at every start. Those already there stay.
func storeCustomLogin() (password string, err error) {
	if err := storeHostedPassword(); err != nil { // makes the app's entry
		return "", err
	}
	cfg, err := loadWorkspaceConfig()
	if err != nil {
		return "", err
	}
	app := cfg.Apps[hosted.App]
	if app.Development == nil {
		app.Development = map[string]string{}
	}
	if app.Development["PASSWORD"] == "" {
		if app.Development["PASSWORD"], err = eightDigits(); err != nil {
			return "", err
		}
	}
	app.Development["USERNAME"] = hosted.App
	return app.Development["PASSWORD"], saveWorkspaceConfig(cfg)
}

// eightDigits is a random password. The first digit is not 0: a deploy may read it
// as a number.
func eightDigits() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(90_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprint(n.Int64() + 10_000_000), nil
}

var loginOK = regexp.MustCompile(`"ok"\s*:\s*true`)

// tryCustomLogin signs in with the new credentials, and not with those of the starter.
func tryCustomLogin(ctx context.Context, username, password string) error {
	host, err := opsHostFor(hosted.App)
	if err != nil {
		return err
	}
	login := func(username, password string) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		body, _ := json.Marshal(map[string]string{"username": username, "password": password})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/api/my/v1/login", bytes.NewReader(body))
		if err != nil {
			return false, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false, err
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if err == nil && resp.StatusCode != http.StatusOK {
			err = fmt.Errorf("the login answers HTTP %d", resp.StatusCode)
		}
		return loginOK.Match(data), err
	}
	ok := false
	for try := 0; ; try++ { // the route of a new user can take some seconds
		if ok, err = login(username, password); err == nil || try == 5 || ctx.Err() != nil {
			break
		}
		time.Sleep(customLoginWait)
	}
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("the login refuses the new credentials")
	}
	if ok, err = login("demo", "demo"); err == nil && ok {
		return errors.New("the login still accepts demo")
	}
	return err
}

// Test seam.
var customLoginWait = 5 * time.Second
