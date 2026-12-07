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
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

func supportDir() string {
	home, _ := os.UserHomeDir()
	return supportDirFor(runtime.GOOS, home, os.Getenv("APPDATA"), os.Getenv("XDG_CONFIG_HOME"))
}

// supportDirFor is where start.sh and the Trustant app write current.ip.
func supportDirFor(goos, home, appData, xdg string) string {
	switch goos {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Trustant")
	case "windows":
		if appData == "" {
			appData = home
		}
		return filepath.Join(appData, "Trustant")
	}
	return filepath.Join(configHome(home, xdg), "trustant")
}

func desktopConfig() string { return desktopConfigs()[0] }

// desktopConfigs lists every Claude Desktop config to register in.
func desktopConfigs() []string {
	home, _ := os.UserHomeDir()
	return desktopConfigsFor(runtime.GOOS, home, os.Getenv("APPDATA"), os.Getenv("LOCALAPPDATA"), os.Getenv("XDG_CONFIG_HOME"))
}

// desktopConfigsFor: on Windows the MSIX (Store / current installer) Claude
// Desktop reads its config from the package's virtualized AppData,
// %LOCALAPPDATA%\Packages\Claude_<id>\LocalCache\Roaming\Claude, and never sees
// %APPDATA%\Claude. Every MSIX one found is returned, plus the classic
// %APPDATA%\Claude when it exists; with neither, %APPDATA%\Claude (issue #279).
func desktopConfigsFor(goos, home, appData, localAppData, xdg string) []string {
	const name = "claude_desktop_config.json"
	switch goos {
	case "darwin":
		return []string{filepath.Join(home, "Library", "Application Support", "Claude", name)}
	case "windows":
		classic := filepath.Join(appData, "Claude")
		var out []string
		if localAppData != "" {
			pkgs, _ := filepath.Glob(filepath.Join(localAppData, "Packages", "Claude_*"))
			for _, p := range pkgs {
				dir := filepath.Join(p, "LocalCache", "Roaming", "Claude")
				if st, err := os.Stat(dir); err == nil && st.IsDir() {
					out = append(out, filepath.Join(dir, name))
				}
			}
		}
		if st, err := os.Stat(classic); (err == nil && st.IsDir()) || len(out) == 0 {
			out = append(out, filepath.Join(classic, name))
		}
		return out
	}
	return []string{filepath.Join(configHome(home, xdg), "Claude", name)}
}

// claudeBin finds the Claude Code CLI: on PATH, else where the native
// installer puts it (~/.local/bin), which is often not on PATH on Windows.
func claudeBin() (string, error) {
	if p, err := exec.LookPath("claude"); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	name := "claude"
	if runtime.GOOS == "windows" {
		name = "claude.exe"
	}
	p := filepath.Join(home, ".local", "bin", name)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p, nil
	}
	return "", errors.New("the claude command is not on PATH nor in ~/.local/bin")
}

func codexConfig() string {
	if d := os.Getenv("CODEX_HOME"); d != "" {
		return filepath.Join(d, "config.toml")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex", "config.toml")
}

func configHome(home, xdg string) string {
	if xdg = strings.TrimSpace(xdg); xdg != "" {
		return xdg
	}
	return filepath.Join(home, ".config")
}

// writeAtomic replaces path through a temporary file. A symlinked path keeps
// its link, an existing file its mode.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".trumcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), mode)
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
