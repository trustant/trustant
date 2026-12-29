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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStarterSeed(t *testing.T) {
	saved, path := starterSeedsDir, os.Getenv("PATH")
	t.Cleanup(func() { starterSeedsDir = saved })
	starterSeedsDir = t.TempDir()
	seed := filepath.Join(starterSeedsDir, "truerp")
	write := func(dir, name, text string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
	}
	app := t.TempDir()
	for _, dir := range []string{seed, app} {
		write(dir, "package.json", "{}")
		write(dir, "package-lock.json", "lock")
	}
	if err := unpackStarterModules(app); !errors.Is(err, errNoStarterModules) {
		t.Fatalf("outside the image: %v", err)
	}
	src := t.TempDir()
	write(src, "node_modules/vite/index.js", "vite")
	write(src, "node_modules/.package-lock.json", "{}")
	old := time.Now().Add(-24 * time.Hour) // the image is older than the checkout
	if err := os.Chtimes(filepath.Join(src, "node_modules/.package-lock.json"), old, old); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("tar", "-czf", filepath.Join(seed, "node_modules.tgz"), "-C", src, "node_modules").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	// Another starter, first in the directory, with other dependencies.
	other := filepath.Join(starterSeedsDir, "another")
	write(other, "package.json", "{}")
	write(other, "package-lock.json", "other")
	write(other, "node_modules.tgz", "broken")
	write(app, "package-lock.json", "another lock")
	if err := unpackStarterModules(app); !errors.Is(err, errNoStarterModules) {
		t.Fatalf("other dependencies must be installed by npm: %v", err)
	}
	write(app, "package-lock.json", "lock")
	if err := unpackStarterModules(app); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(app, "node_modules/vite/index.js")); string(b) != "vite" {
		t.Error("not unpacked")
	}
	t.Setenv("PATH", t.TempDir()) // no npm: running it would fail
	if err := ensureFreshNodeModules(context.Background(), app); err != nil {
		t.Errorf("npm install must not run again: %v", err)
	}
	t.Setenv("PATH", path)
	if left, _ := filepath.Glob(filepath.Join(app, ".seed-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	// A broken archive leaves nothing that looks installed.
	broken := t.TempDir()
	write(broken, "package.json", "{}")
	write(broken, "package-lock.json", "lock")
	write(seed, "node_modules.tgz", "broken")
	if err := unpackStarterModules(broken); err == nil {
		t.Error("a broken archive is an error")
	}
	if _, err := os.Stat(filepath.Join(broken, "node_modules")); err == nil {
		t.Error("half unpacked")
	}
}

// A hosted app is cloned from its starter in the image, else from GitHub; its
// origin is the public one in both cases.
func TestHostedAppFromTheImage(t *testing.T) {
	hostedTestEnv(t)
	savedSeeds, savedHost := starterSeedsDir, hostedStarterHost
	t.Cleanup(func() { starterSeedsDir, hostedStarterHost = savedSeeds, savedHost })
	starterSeedsDir, hostedStarterHost = t.TempDir(), t.TempDir()+"/"
	repo := func(dir string) {
		t.Helper()
		if out, err := exec.Command("git", "init", "--bare", "-b", "main", dir).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	repo(filepath.Join(starterSeedsDir, "trureact", "repo.git"))
	repo(filepath.Join(starterSeedsDir, "truerp", "repo.git"))
	repo(hostedStarterHost + "trustable-ai/truchat")
	for app, starter := range map[string]string{"react1": "trustable-ai/trureact", "erp1": "trustable-ai/truerp", "chat1": "trustable-ai/truchat"} {
		hosted.App, hosted.Starter = app, starter
		if err := createHostedApp(context.Background()); err != nil {
			t.Fatalf("%s: %v", starter, err)
		}
		out, _ := exec.Command("git", "--git-dir", filepath.Join(WorkspaceDir, "workspace", app), "remote", "get-url", "origin").Output()
		if strings.TrimSpace(string(out)) != hostedStarterHost+starter {
			t.Errorf("%s: origin %s", starter, out)
		}
	}
}

// The image must hold what starterseed.go looks for.
func TestDockerfileInstallsTheStarters(t *testing.T) {
	for file, wants := range map[string][]string{
		"../image/Dockerfile":  {"ARG STARTERS", `SEED="` + starterSeedsDir + `/$name"`, "https://github.com/trustable-ai/$name", "node_modules.tgz", "repo.git"},
		"../image/image.sh":    {"../util/starters.txt", "https://github.com/trustable-ai/$name", `--build-arg "STARTERS=$STARTERS"`},
		"../util/starters.txt": {strings.TrimPrefix(mcpDefaultStarter, "trustable-ai/")},
	} {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(string(data), want) {
				t.Errorf("%s lacks %q", file, want)
			}
		}
	}
}
