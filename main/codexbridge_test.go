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
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A Responses request of Codex becomes a Chat Completions one.
func TestCodexBridgeTranslatesTheRequest(t *testing.T) {
	var req codexJSON
	json.Unmarshal([]byte(`{
	  "model": "qwen", "instructions": "You are Codex.", "parallel_tool_calls": false,
	  "input": [
	    {"type":"message","role":"developer","content":[{"type":"input_text","text":"Sandbox: full"}]},
	    {"type":"message","role":"user","content":[{"type":"input_text","text":"list files"}]},
	    {"type":"reasoning","summary":[],"encrypted_content":"x"},
	    {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Looking."}]},
	    {"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"command\":[\"ls\"]}"},
	    {"type":"custom_tool_call","call_id":"c2","name":"apply_patch","input":"*** Begin Patch"},
	    {"type":"function_call","call_id":"c3","namespace":"mcp__db","name":"query","arguments":"{}"},
	    {"type":"function_call_output","call_id":"c1","output":"a.txt"},
	    {"type":"custom_tool_call_output","call_id":"c2","output":[{"type":"input_text","text":"Done"}]},
	    {"type":"message","role":"developer","content":[{"type":"input_text","text":"Model changed"}]},
	    {"type":"message","role":"user","content":[{"type":"input_text","text":"see"},{"type":"input_image","image_url":"data:image/png;base64,AA"}]}
	  ],
	  "tools": [
	    {"type":"function","name":"shell","description":"Run","strict":false,"parameters":{"type":"object","properties":{"command":{"type":"array"}}}},
	    {"type":"custom","name":"apply_patch","description":"Patch files","format":{"type":"grammar","syntax":"lark","definition":"start: x"}},
	    {"type":"namespace","name":"mcp__db","description":"Database","tools":[{"type":"function","name":"query","description":"Run SQL","parameters":{"type":"object"}}]},
	    {"type":"web_search"}
	  ]}`), &req)
	chat, known := codexChatRequest(req, 4096)
	got, _ := json.Marshal(chat)
	want := `{"max_tokens":4096,"messages":[` +
		`{"content":"You are Codex.\n\nSandbox: full","role":"system"},` +
		`{"content":"list files","role":"user"},` +
		`{"content":"Looking.","role":"assistant","tool_calls":[` +
		`{"function":{"arguments":"{\"command\":[\"ls\"]}","name":"shell"},"id":"c1","type":"function"},` +
		`{"function":{"arguments":"{\"input\":\"*** Begin Patch\"}","name":"apply_patch"},"id":"c2","type":"function"},` +
		`{"function":{"arguments":"{}","name":"mcp__db__query"},"id":"c3","type":"function"}]},` +
		`{"content":"a.txt","role":"tool","tool_call_id":"c1"},` +
		`{"content":"Done","role":"tool","tool_call_id":"c2"},` +
		`{"content":"Model changed","role":"user"},` +
		`{"content":[{"text":"see","type":"text"},{"image_url":{"url":"data:image/png;base64,AA"},"type":"image_url"}],"role":"user"}],` +
		`"model":"qwen","parallel_tool_calls":false,"stream":true,"stream_options":{"include_usage":true},"tool_choice":"auto","tools":[` +
		`{"function":{"description":"Run","name":"shell","parameters":{"properties":{"command":{"type":"array"}},"type":"object"}},"type":"function"},` +
		`{"function":{"description":"Patch files\n\nThe input must follow this lark grammar:\nstart: x","name":"apply_patch","parameters":{"properties":{"input":{"description":"The whole input of the tool, as plain text","type":"string"}},"required":["input"],"type":"object"}},"type":"function"},` +
		`{"function":{"description":"Run SQL","name":"mcp__db__query","parameters":{"type":"object"}},"type":"function"}]}`
	if string(got) != want {
		t.Fatalf("chat request:\n%s\nwant:\n%s", got, want)
	}
	if !known.custom["apply_patch"] || known.custom["shell"] || known.namespaced["mcp__db__query"] != [2]string{"mcp__db", "query"} {
		t.Fatalf("tools: %v", known)
	}
}

// codexEvents parses the Responses stream the bridge wrote.
func codexEvents(t *testing.T, stream string) []codexJSON {
	t.Helper()
	var events []codexJSON
	for _, block := range strings.Split(strings.TrimSpace(stream), "\n\n") {
		name, data, found := strings.Cut(block, "\ndata: ")
		var event codexJSON
		if !found || json.Unmarshal([]byte(data), &event) != nil || "event: "+codexStr(event["type"]) != name {
			t.Fatalf("bad event block: %q", block)
		}
		events = append(events, event)
	}
	return events
}

// The Chat Completions stream comes back as Responses events: thinking, text
// as it arrives, one item per tool call, then the usage.
func TestCodexBridgeTranslatesTheStream(t *testing.T) {
	upstream := strings.Join([]string{
		`data: {"choices":[{"delta":{"role":"assistant","reasoning_content":"Hmm"}}]}`,
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`,
		`data: {"choices":[{"delta":{"content":"lo"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"c1","function":{"name":"shell","arguments":"{\"comm"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"and\":[\"ls\"]}"}},{"index":1,"id":"c2","function":{"name":"apply_patch","arguments":"{\"input\":\"*** Begin\"}"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":2,"id":"c3","function":{"name":"mcp__db__query","arguments":"{}"}}]}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		`data: [DONE]`, ``,
	}, "\n\n")
	var out bytes.Buffer
	codexStreamResponse(&out, strings.NewReader(upstream), "qwen", codexTools{
		custom:     map[string]bool{"apply_patch": true},
		namespaced: map[string][2]string{"mcp__db__query": {"mcp__db", "query"}},
	})
	events := codexEvents(t, out.String())
	var kinds, text []string
	var items []codexJSON
	for i, event := range events {
		if n, _ := event["sequence_number"].(float64); int(n) != i {
			t.Fatalf("event %d has sequence %v", i, event["sequence_number"])
		}
		kinds = append(kinds, codexStr(event["type"]))
		switch event["type"] {
		case "response.output_text.delta":
			text = append(text, codexStr(event["delta"]))
		case "response.output_item.done":
			items = append(items, event["item"].(codexJSON))
		}
	}
	if kinds[0] != "response.created" || kinds[len(kinds)-1] != "response.completed" {
		t.Fatalf("events: %v", kinds)
	}
	if strings.Join(text, "|") != "Hel|lo" {
		t.Fatalf("text deltas: %v", text)
	}
	got, _ := json.Marshal(items)
	for _, want := range []string{
		`"type":"reasoning"`, `"summary":[{"text":"Hmm","type":"summary_text"}]`,
		`"content":[{"annotations":[],"text":"Hello","type":"output_text"}]`,
		`"arguments":"{\"command\":[\"ls\"]}","call_id":"c1"`, `"name":"shell"`, `"type":"function_call"`,
		`"call_id":"c2"`, `"input":"*** Begin","name":"apply_patch"`, `"type":"custom_tool_call"`,
		`"call_id":"c3","id"`, `"name":"query","namespace":"mcp__db"`,
	} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("missing %s in items:\n%s", want, got)
		}
	}
	completed := events[len(events)-1]["response"].(codexJSON)
	usage, _ := json.Marshal(completed["usage"])
	if completed["status"] != "completed" || len(completed["output"].([]interface{})) != 5 ||
		!strings.Contains(string(usage), `"input_tokens":10`) || !strings.Contains(string(usage), `"output_tokens":5`) {
		t.Fatalf("completed: %v", completed)
	}

	// An error in the middle of the stream ends in response.failed.
	out.Reset()
	codexStreamResponse(&out, strings.NewReader("data: {\"error\":{\"message\":\"overloaded\"}}\n\n"), "qwen", codexTools{})
	failed := codexEvents(t, out.String())
	if last := failed[len(failed)-1]; last["type"] != "response.failed" || !strings.Contains(out.String(), "overloaded") {
		t.Fatalf("failure: %s", out.String())
	}
}

// The bridge asks for its own token, and an error of the AI reaches Codex as it is.
func TestCodexBridgeAsksForItsToken(t *testing.T) {
	post := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"m","input":"hi"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		handleCodexBridge(rec, req)
		return rec
	}
	if rec := post("wrong"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("a wrong token must be refused: %d", rec.Code)
	}
	if rec := post(""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token must be refused: %d", rec.Code)
	}
	if env := strings.Join(codexEnvFor(""), " "); env != codexAPIKeyEnv+"="+codexBridgeToken {
		t.Fatalf("TruACP must get the token of the bridge, not the key of the AI: %q", env)
	}
	if env := codexEnvFor("/x/codex"); len(env) != 2 || env[1] != "CODEX_HOME=/x/codex" {
		t.Fatalf("with CODEX_HOME: %q", env)
	}
}

// Live, on request only: the real `codex` answers a prompt and runs a command
// through the bridge, against the AI of the workspace configuration.
//
//	WORKSPACE_DIR=data/workspace TRUSTANT_CODEX_LIVE=1 go test -run TestCodexBridgeLive -v .
func TestCodexBridgeLive(t *testing.T) {
	if os.Getenv("TRUSTANT_CODEX_LIVE") == "" {
		t.Skip("set TRUSTANT_CODEX_LIVE=1 to call the configured AI through the real codex")
	}
	previous := WorkspaceDir
	WorkspaceDir = os.Getenv("WORKSPACE_DIR")
	defer func() { WorkspaceDir = previous }()
	cfg, err := loadTrustantConfig()
	if err != nil || piDefaultModel(cfg) == "" {
		t.Fatalf("no configured model: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(handleCodexBridge))
	defer server.Close()
	home, work := t.TempDir(), t.TempDir()
	config := strings.Replace(codexConfigWith("", cfg), codexBridgeBaseURL(), server.URL+"/v1", 1)
	os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600)
	os.WriteFile(filepath.Join(work, "secret.txt"), []byte("the word is PINEAPPLE-42\n"), 0600)
	cmd := exec.Command("codex", "exec", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox",
		"Read the file secret.txt with a shell command. Then call the get_goal tool once. Then reply with the word the file holds.")
	cmd.Dir = work
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home, codexAPIKeyEnv+"="+codexBridgeToken)
	out, err := cmd.CombinedOutput()
	t.Logf("codex:\n%s", out)
	if err != nil || !strings.Contains(string(out), "PINEAPPLE-42") {
		t.Fatalf("codex did not answer through the bridge: %v", err)
	}
}
