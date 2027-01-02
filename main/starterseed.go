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

// The starters of util/starters.txt, already cloned and installed in the image
// (image/Dockerfile, spec/build.md): a new app made from one needs no download and
// no npm install. Outside the image the directory does not exist and nothing changes.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// starterSeedsDir has a directory for each starter, with repo.git (the starter,
// bare), its package.json and package-lock.json, and node_modules.tgz installed
// from them.
var starterSeedsDir = "/opt/trustant/starters"

var errNoStarterModules = errors.New("no installed dependencies for this app")

// starterModules is the archive in the image with exactly the dependencies a
// checkout asks for (same package.json and same lock file), or "".
func starterModules(workbenchPath string) string {
	archives, _ := filepath.Glob(filepath.Join(starterSeedsDir, "*", "node_modules.tgz"))
	for _, archive := range archives {
		same := true
		for _, name := range []string{"package.json", "package-lock.json"} {
			want, err := os.ReadFile(filepath.Join(filepath.Dir(archive), name))
			got, err2 := os.ReadFile(filepath.Join(workbenchPath, name))
			same = same && err == nil && err2 == nil && bytes.Equal(got, want)
		}
		if same {
			return archive
		}
	}
	return ""
}

// unpackStarterModules gives a checkout the dependencies in the image, if they
// are there.
func unpackStarterModules(workbenchPath string) error {
	archive := starterModules(workbenchPath)
	if archive == "" {
		return errNoStarterModules
	}
	// Unpacked aside: an interrupted one must not look installed.
	tmp, err := os.MkdirTemp(workbenchPath, ".seed-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if out, err := exec.Command("tar", "-xzf", archive, "-C", tmp).CombinedOutput(); err != nil {
		return fmt.Errorf("unpacking %s: %v %s", archive, err, strings.TrimSpace(string(out)))
	}
	// tar keeps the date of the image: older than the checkout, it would make
	// ensureFreshNodeModules run npm install all the same.
	now := time.Now()
	if err := os.Chtimes(filepath.Join(tmp, "node_modules", ".package-lock.json"), now, now); err != nil {
		return err
	}
	return os.Rename(filepath.Join(tmp, "node_modules"), filepath.Join(workbenchPath, "node_modules"))
}
