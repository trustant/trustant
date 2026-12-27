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
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Codex, the third TruACP agent (spec/366-restore-codex.md), uses the AI chosen
// in Configure, like Pi and Hermes: this file writes a custom provider in
// Codex's config.toml that points at the bridge (codexbridge.go), which calls
// that AI. There is no ChatGPT login.

const (
	// codexProvider is the id of the provider in config.toml. Codex reserves
	// openai, ollama and lmstudio.
	codexProvider = "trustant"
	// codexAPIKeyEnv is the variable the provider reads its key from: the token
	// of the bridge, never the key of the AI. TruACP gets it at launch
	// (codexEnv), and its presence tells TruACP that Codex needs no login.
	codexAPIKeyEnv = "TRUSTANT_CODEX_API_KEY"
	// codexDocBudget is Codex's project_doc_max_bytes. Its default, 32768, is
	// less than the app's AGENTS.md (about 64 KB), which Codex then reads only
	// in part, with a warning in the chat.
	codexDocBudget = 262144
)

// codexHome is CODEX_HOME when the server has one (the image puts it on the
// workspace volume), else Codex's default ~/.codex (the VM).
func codexHome() string {
	if home := strings.TrimSpace(os.Getenv("CODEX_HOME")); home != "" {
		return home
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

// codexEnv is what launch adds to TruACP's environment for Codex: the token of
// the bridge, and CODEX_HOME when the server has one. Codex refuses to
// start when that directory is missing, and it holds the sessions.
func codexEnv() []string {
	cfg, err := loadTrustantConfig()
	if err != nil {
		log.Printf("codex: configuration not loaded: %s", err)
	}
	if err := writeCodexConfig(cfg); err != nil {
		log.Printf("codex: configuration not written: %s", err)
	}
	return codexEnvFor(strings.TrimSpace(os.Getenv("CODEX_HOME")))
}

func codexEnvFor(home string) []string {
	env := []string{codexAPIKeyEnv + "=" + codexBridgeToken}
	if home != "" {
		env = append(env, "CODEX_HOME="+home)
	}
	return env
}

// codexConfigMu serializes the rewrites of config.toml.
var codexConfigMu sync.Mutex

// writeCodexConfig points Codex at the provider and model chosen in Configure
// and raises its instruction budget, keeping the rest of config.toml. Without a
// chosen model only the budget is written.
func writeCodexConfig(cfg *trustantConfig) error {
	codexConfigMu.Lock()
	defer codexConfigMu.Unlock()
	home := codexHome()
	if err := os.MkdirAll(home, 0700); err != nil {
		return err
	}
	path := filepath.Join(home, "config.toml")
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	updated := codexConfigWith(string(data), cfg)
	if updated == string(data) {
		return nil
	}
	return os.WriteFile(path, []byte(updated), 0600)
}

// codexConfigWith returns config.toml with Trustant's keys. project_doc_max_bytes
// is added only when missing: a value the user wrote stays. With a chosen model,
// `model`, `model_provider`, `model_context_window` and the provider's own table
// are replaced. Top-level keys go first, because they must come before any table.
func codexConfigWith(data string, cfg *trustantConfig) string {
	model := piDefaultModel(cfg)
	var top, tables []string
	inTables, inOurs, hasBudget := false, false, false
	ours := "[model_providers." + codexProvider + "]"
	for _, line := range strings.Split(strings.TrimRight(data, "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") {
			inTables, inOurs = true, trimmed == ours
		}
		if !inTables {
			key := strings.TrimSpace(strings.SplitN(trimmed, "=", 2)[0])
			hasBudget = hasBudget || key == "project_doc_max_bytes"
			managed := key == "model" || key == "model_provider" || key == "model_context_window"
			if !(managed && model != "") && !(trimmed == "" && len(top) == 0) {
				top = append(top, line)
			}
			continue
		}
		if !(inOurs && model != "") {
			tables = append(tables, line)
		}
	}
	trimBlank := func(lines []string) []string {
		for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
			lines = lines[:len(lines)-1]
		}
		return lines
	}
	var out []string
	if model != "" {
		out = append(out, "model = "+strconv.Quote(model), "model_provider = "+strconv.Quote(codexProvider))
		if limits := cfg.Models[model]; limits != nil && limits.MaxToken > 0 {
			out = append(out, fmt.Sprintf("model_context_window = %d", limits.MaxToken))
		}
	}
	if !hasBudget {
		out = append(out, fmt.Sprintf("project_doc_max_bytes = %d", codexDocBudget))
	}
	out = append(out, trimBlank(top)...)
	if tables = trimBlank(tables); len(tables) > 0 {
		out = append(append(out, ""), tables...)
	}
	if model != "" {
		// Codex speaks only the Responses API: the bridge serves it.
		out = append(out, "", ours,
			`name = "Trustant"`,
			"base_url = "+strconv.Quote(codexBridgeBaseURL()),
			"env_key = "+strconv.Quote(codexAPIKeyEnv),
			`wire_api = "responses"`)
	}
	return strings.Join(out, "\n") + "\n"
}
