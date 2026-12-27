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
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMCPDesktopNames: on the user's machine the tools start with desktop_, in
// the list, the texts and the views; in hosted mode nothing changes (#379).
func TestMCPDesktopNames(t *testing.T) {
	mcpTestEnv(t)
	cs := connectTestMCP(t)
	for _, name := range []string{"desktop_files_list", "files_list"} {
		if out, isErr := callText(t, cs, name, nil); isErr {
			t.Errorf("%s: %s", name, out)
		}
	}
	list, err := cs.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil || len(list.Tools) == 0 {
		t.Fatal(err)
	}
	// Listed twice: the prefix must not pile up on the server's own tools.
	list, err = cs.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if strings.Count(tool.Name, mcpDesktopPrefix) != 1 || tool.Name == "desktop_disable" {
			t.Errorf("tool %s", tool.Name)
		}
	}

	const text = "call app_show, then postgres__execute_sql; not my_app_show or app_showcase"
	const script = "const PREFIX = '" + mcpToolPrefixMark + "'"
	if got := mcpNamed(text); got != "call desktop_app_show, then desktop_postgres__execute_sql; not my_app_show or app_showcase" {
		t.Error(got)
	}
	if got := withToolPrefix(script); got != "const PREFIX = 'desktop_'" {
		t.Error(got)
	}
	if !strings.Contains(mcpInstructions(), "desktop_apps_list") {
		t.Error("the instructions must name the desktop_ tools")
	}
	hosted.Enabled = true
	defer func() { hosted.Enabled = false }()
	if got := mcpNamed(text); got != text {
		t.Error(got)
	}
	if got := withToolPrefix(script); got != "const PREFIX = ''" {
		t.Error(got)
	}
	if strings.Contains(mcpInstructions(), mcpDesktopPrefix) {
		t.Error("the hosted instructions must keep the plain names")
	}
}
