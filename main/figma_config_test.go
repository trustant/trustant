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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestFigmaTokenIsPrivateAndWriteOnly(t *testing.T) {
	previous := WorkspaceDir
	WorkspaceDir = t.TempDir()
	t.Cleanup(func() { WorkspaceDir = previous })

	const token = "figd_private_value"
	if err := updateSecretToken("Figma token", figmaTokenPath(), token, false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(figmaTokenPath())
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("token file: %v %v", info, err)
	}
	payload, err := configurationPayload(&trustantConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if text := fmt.Sprint(payload); strings.Contains(text, token) || !strings.Contains(text, "figma:map[has_token:true]") {
		t.Fatalf("payload: %s", text)
	}
	// Empty keeps it, clear removes it, whitespace is refused without a leak.
	if err := updateSecretToken("Figma token", figmaTokenPath(), "", false); err != nil || !hasFigmaToken() {
		t.Fatalf("empty update dropped the token: %v", err)
	}
	if err := updateSecretToken("Figma token", figmaTokenPath(), "a b", false); err == nil || strings.Contains(err.Error(), "a b") {
		t.Fatalf("whitespace: %v", err)
	}
	if err := updateSecretToken("Figma token", figmaTokenPath(), "", true); err != nil || hasFigmaToken() {
		t.Fatalf("clear: %v", err)
	}
}

func TestFigmaTokenHasItsOwnEndpoint(t *testing.T) {
	previous := WorkspaceDir
	WorkspaceDir = t.TempDir()
	t.Cleanup(func() { WorkspaceDir = previous })

	for _, step := range []struct {
		method, body string
		status       int
		answer       string
		saved        string
	}{
		{"POST", `{"token":" figd_one "}`, 200, `"has_token":true`, "figd_one"},
		{"POST", `{"token":""}`, 400, "Paste a token first", "figd_one"},
		{"POST", `{"token":"a b"}`, 400, "whitespace", "figd_one"},
		{"POST", `{`, 400, "Invalid request", "figd_one"},
		{"GET", "", 405, "not allowed", "figd_one"},
		{"POST", `{"token":"figd_two"}`, 200, `"has_token":true`, "figd_two"},
		{"DELETE", "", 200, `"has_token":false`, ""},
		{"DELETE", "", 200, `"has_token":false`, ""},
	} {
		w := httptest.NewRecorder()
		handleFigmaToken(w, httptest.NewRequest(step.method, "/api/figma/token", strings.NewReader(step.body)))
		if w.Code != step.status || !strings.Contains(w.Body.String(), step.answer) || strings.Contains(w.Body.String(), "figd_") {
			t.Errorf("%s %s = %d %s", step.method, step.body, w.Code, w.Body)
		}
		if got := readFigmaToken(); got != step.saved {
			t.Errorf("%s %s: saved %q, want %q", step.method, step.body, got, step.saved)
		}
	}
}

func TestVisionReachesPiModels(t *testing.T) {
	yes, no := true, false
	models := buildPiModels(&trustantConfig{Provider: "private", Models: map[string]*ModelLimits{
		"a": {Vision: &yes}, "b": {Vision: &no}, "c": {},
	}})
	for i, want := range []any{[]string{"text", "image"}, nil, nil} {
		if got := models[i]["input"]; !reflect.DeepEqual(got, want) {
			t.Errorf("model %v input = %v, want %v", models[i]["id"], got, want)
		}
	}
}

// The catalog replaces the models without saying which accept images.
func TestCatalogUpdateKeepsVision(t *testing.T) {
	previous := WorkspaceDir
	WorkspaceDir = t.TempDir()
	t.Cleanup(func() { WorkspaceDir = previous })
	probe := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(probe.Close)

	post := func(provider, models string) map[string]*ModelLimits {
		t.Helper()
		body := fmt.Sprintf(`{"provider":%q,"base_url":%q,"api_key":"k","pi":{"default":"a"},"models":%s}`, provider, probe.URL, models)
		w := httptest.NewRecorder()
		handlePostConfiguration(w, httptest.NewRequest(http.MethodPost, "/api/configuration", strings.NewReader(body)))
		cfg, err := loadWorkspaceConfig()
		if w.Code != http.StatusOK || err != nil {
			t.Fatalf("%d %s %v", w.Code, w.Body, err)
		}
		return cfg.Models
	}
	show := func(v *bool) string {
		if v == nil {
			return "unknown"
		}
		return fmt.Sprint(*v)
	}
	post("trustant", `{"a":{"vision":true},"b":{"vision":false},"c":{"vision":true},"old":{"vision":true}}`)
	got := post("trustant", `{"a":{"maxToken":5},"b":{},"c":{"vision":false},"new":{}}`)
	if text := show(got["a"].Vision) + show(got["b"].Vision) + show(got["c"].Vision) + show(got["new"].Vision); text != "truefalsefalseunknown" || len(got) != 4 || got["a"].MaxToken != 5 {
		t.Errorf("after a catalog update: %s, %v", text, got)
	}
	if got := post("private", `{"a":{}}`); got["a"].Vision != nil {
		t.Error("kept from another provider")
	}
}

func TestOllamaVisionFillsOnlyUnknownModels(t *testing.T) {
	asked := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			fmt.Fprint(w, `{"models":[{"name":"seeing"},{"name":"blind"},{"name":"chosen"},{"name":"old"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		asked += string(body)
		switch {
		case strings.Contains(string(body), "seeing"):
			fmt.Fprint(w, `{"capabilities":["completion","vision"]}`)
		case strings.Contains(string(body), "blind"):
			fmt.Fprint(w, `{"capabilities":["completion"]}`)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	original := OllamaEndpoint
	OllamaEndpoint = server.URL
	t.Cleanup(func() { OllamaEndpoint = original })

	no := false
	cfg := &trustantConfig{Provider: "ollama", BaseURL: "http://localhost:11434/v1", Models: map[string]*ModelLimits{
		"chosen": {Vision: &no}, "not-installed": {},
	}}
	mergeLocalOllamaModels(cfg)
	if v := cfg.Models["seeing"].Vision; v == nil || !*v {
		t.Error("seeing: vision not detected")
	}
	if v := cfg.Models["blind"].Vision; v == nil || *v {
		t.Error("blind: want a definite no")
	}
	if cfg.Models["old"].Vision != nil || cfg.Models["not-installed"].Vision != nil {
		t.Error("an unanswered model must stay unknown")
	}
	if *cfg.Models["chosen"].Vision || strings.Contains(asked, "chosen") {
		t.Error("the user's choice was replaced")
	}
}
