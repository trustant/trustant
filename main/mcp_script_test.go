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
	"strings"
	"testing"
)

// util/mcp.py configures local agents and proxies them to /mcp. The
// invariants that are easy to regress: listen on loopback only and refuse
// foreign Host headers (it injects the bearer with no check of its own), inject
// the bearer only on /mcp, push the token BEFORE writing any agent config,
// keep the token on the user's machine (never in the repo, .env or an agent
// config), and replace an existing agent entry instead of duplicating it.
// Behaviour is covered by util/mcp_test.py; this guards the source.
func TestMCPClientScript(t *testing.T) {
	data, err := os.ReadFile("../util/mcp.py")
	if err != nil {
		t.Fatal(err)
	}
	py := string(data)
	for _, want := range []string{
		"/api/v1/token", "/api/v1/current", "token.mcp", "mcp-remote", "--allow-http", "mcp_servers.",
		`"--scope", "user"`, `"--transport", "http"`, "DEFAULT_PORT = 8912",
		`ThreadingHTTPServer(("127.0.0.1"`, "allowed_host", "Library/Application Support/Trustant",
		`"--dotmcp"`, `"--all"`, "unconfigure(a)",
	} {
		if !strings.Contains(py, want) {
			t.Errorf("mcp.py must contain %q", want)
		}
	}
	if strings.Contains(py, "TRUSTANT_TOKEN=") || strings.Contains(py, "main/.env") {
		t.Error("mcp.py must not read or write the token through .env")
	}
	if strings.Contains(py, "0.0.0.0") {
		t.Error("mcp.py must listen on 127.0.0.1 only")
	}
	// The agents get the local proxy URL and no secret.
	for _, fn := range []string{"def claude_add", "def desktop_add", "def codex_block", "def dotmcp_add"} {
		body := py[strings.Index(py, fn):]
		body = body[:strings.Index(body[1:], "\ndef ")+1]
		if strings.Contains(body, "token") || strings.Contains(body, "Bearer") {
			t.Errorf("%s must not put the token in the agent config", fn)
		}
	}
	// start: save + PUT come before the agents are configured.
	start := py[strings.Index(py, "    # start\n"):]
	if put, cfg := strings.Index(start, "put_token("), strings.Index(start, "configure(a"); put < 0 || cfg < 0 || put > cfg {
		t.Error("mcp.py start must PUT the token before configuring agents")
	}
	// start (non-dry path): bind the port first, so a busy port changes neither token nor agents.
	if bind, save := strings.Index(start, "bind(router)"), strings.Index(start, "save_token(tok, False)"); bind < 0 || save < 0 || bind > save {
		t.Error("mcp.py start must bind the port before saving the token or configuring agents")
	}
	// Idempotent: remove-then-add for Claude Code, strip-then-append for Codex.
	if !strings.Contains(py, `run(["claude", "mcp", "remove", "--scope", "user", NAME]`) || !strings.Contains(py, "text = codex_strip_text(text)") {
		t.Error("mcp.py must replace existing entries, not duplicate them")
	}
}
