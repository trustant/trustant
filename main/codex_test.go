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
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func codexTestConfig() *trustantConfig {
	return &trustantConfig{
		Provider: "private",
		BaseURL:  "http://ai.example:8000/v1/",
		APIKey:   "sk-secret",
		Pi:       &piConfig{Default: "qwen"},
		Models:   map[string]*ModelLimits{"qwen": {MaxToken: 131072}},
	}
}

// Codex uses the AI chosen in Configure (spec/366-restore-codex.md): a custom
// provider on the Responses API, its key in a variable, never in the file.
func TestCodexConfigUsesTheConfiguredAI(t *testing.T) {
	want := `model = "qwen"
model_provider = "trustant"
model_context_window = 131072
project_doc_max_bytes = 262144

[model_providers.trustant]
name = "Trustant"
base_url = "http://127.0.0.1:8911/v1"
env_key = "TRUSTANT_CODEX_API_KEY"
wire_api = "responses"
`
	got := codexConfigWith("", codexTestConfig())
	if got != want {
		t.Fatalf("config.toml:\n%s", got)
	}
	if strings.Contains(got, "sk-secret") || strings.Contains(got, "ai.example") {
		t.Fatal("neither the key nor the address of the AI belong in config.toml: Codex talks to the bridge")
	}
	if again := codexConfigWith(got, codexTestConfig()); again != got {
		t.Fatalf("a second write must change nothing:\n%s", again)
	}
}

// The rest of config.toml stays: the user's keys and tables, and a budget the
// user wrote. A changed model replaces the old one.
func TestCodexConfigKeepsTheUsersConfig(t *testing.T) {
	user := `model = "gpt-5"
project_doc_max_bytes = 1000
approval_policy = "never"

[mcp_servers.a]
command = "a"

[model_providers.trustant]
base_url = "http://old/v1"

[projects."/x"]
trust_level = "trusted"
`
	got := codexConfigWith(user, codexTestConfig())
	for _, want := range []string{
		"model = \"qwen\"\n", "project_doc_max_bytes = 1000\n", "approval_policy = \"never\"\n",
		"[mcp_servers.a]\ncommand = \"a\"\n", "[projects.\"/x\"]\ntrust_level = \"trusted\"\n",
		"base_url = \"http://127.0.0.1:8911/v1\"\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in:\n%s", want, got)
		}
	}
	for _, gone := range []string{"gpt-5", "http://old/v1", "262144"} {
		if strings.Contains(got, gone) {
			t.Fatalf("%q must be gone:\n%s", gone, got)
		}
	}
	if strings.Index(got, "approval_policy") > strings.Index(got, "[mcp_servers.a]") {
		t.Fatalf("top-level keys must stay before the tables:\n%s", got)
	}
	if again := codexConfigWith(got, codexTestConfig()); again != got {
		t.Fatalf("a second write must change nothing:\n%s", again)
	}
	// Without a chosen model only the budget is added.
	if got := codexConfigWith("model = \"gpt-5\"\n", &trustantConfig{}); got != "project_doc_max_bytes = 262144\nmodel = \"gpt-5\"\n" {
		t.Fatalf("without a model: %q", got)
	}
}

// The file goes to CODEX_HOME (the image) or ~/.codex (the VM), private.
func TestCodexConfigIsWrittenInCodexHome(t *testing.T) {
	userHome := t.TempDir()
	t.Setenv("HOME", userHome)
	t.Setenv("CODEX_HOME", "")
	if err := writeCodexConfig(codexTestConfig()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(userHome, ".codex", "config.toml")
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("~/.codex/config.toml must be written private: %v, %v", info, err)
	}
	home := filepath.Join(t.TempDir(), "state", "codex")
	t.Setenv("CODEX_HOME", home)
	if err := writeCodexConfig(codexTestConfig()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0700 {
		t.Fatalf("CODEX_HOME must be created private: %v, %v", info, err)
	}
	if data, _ := os.ReadFile(filepath.Join(home, "config.toml")); !strings.Contains(string(data), `model_provider = "trustant"`) {
		t.Fatalf("CODEX_HOME/config.toml: %q", data)
	}
}
