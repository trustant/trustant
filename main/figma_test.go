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
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const figmaTestPNG = "\x89PNG\r\n\x1a\nrest"

func figmaTestApp(t *testing.T, app string) string {
	t.Helper()
	dir := filepath.Join(WorkbenchDir, app, "design", "shop")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	design := `{"version":1,"id":"shop","name":"` + app + ` shop","revision":2,"updatedAt":"2026-01-01","screens":[{"id":"home","name":"Home"}]}`
	if err := os.WriteFile(filepath.Join(dir, "design.json"), []byte(design), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func figmaTestSetup(t *testing.T) *time.Time {
	t.Helper()
	previousDir, previousBridge := WorkbenchDir, figmaPlugin
	WorkbenchDir, figmaPlugin = t.TempDir(), newFigmaBridge()
	now := time.Now()
	figmaPlugin.now = func() time.Time { return now }
	t.Cleanup(func() { WorkbenchDir, figmaPlugin = previousDir, previousBridge })
	return &now
}

func figmaCall(handler http.HandlerFunc, method, target, token, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler(w, r)
	return w
}

var (
	figmaTestDesigns = figmaPluginAPI(http.MethodGet, withFigmaApp(handleFigmaPluginDesigns))
	figmaTestResult  = figmaPluginAPI(http.MethodPost, withFigmaApp(handleFigmaPluginResult))
)

func TestFigmaPairing(t *testing.T) {
	now := figmaTestSetup(t)
	figmaTestApp(t, "firstapp")
	figmaTestApp(t, "secondapp")

	pair := func(app string) string {
		w := figmaCall(handleFigmaPairCode, "POST", "/api/figma/pair", "", `{"name":"`+app+`"}`)
		var got struct{ Code string }
		if json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || len(got.Code) != 9 {
			t.Fatalf("pair: %d %s", w.Code, w.Body)
		}
		return got.Code
	}
	for _, name := range []string{"", "../firstapp", "missingapp"} {
		if w := figmaCall(handleFigmaPairCode, "POST", "/", "", `{"name":"`+name+`"}`); w.Code != 404 {
			t.Errorf("pair %q: %d", name, w.Code)
		}
	}

	replaced := pair("firstapp")
	code := pair("firstapp")
	if _, _, err := figmaPlugin.exchange(replaced); err == nil {
		t.Error("a replaced code still works")
	}
	token, app, err := figmaPlugin.exchange(strings.ToLower(code))
	if err != nil || app != "firstapp" {
		t.Fatalf("exchange: %s %v", app, err)
	}
	if _, _, err := figmaPlugin.exchange(code); err == nil {
		t.Error("a code works twice")
	}
	w := figmaCall(figmaTestDesigns, "GET", "/", token, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "firstapp shop") || strings.Contains(w.Body.String(), "secondapp") {
		t.Errorf("designs: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"", "wrong", code} {
		if w := figmaCall(figmaTestDesigns, "GET", "/", bad, ""); w.Code != 401 {
			t.Errorf("token %q: %d", bad, w.Code)
		}
	}

	expired := pair("secondapp")
	*now = now.Add(figmaCodeTTL)
	if _, _, err := figmaPlugin.exchange(expired); err == nil {
		t.Error("an expired code works")
	}
	*now = now.Add(figmaTokenTTL)
	if w := figmaCall(figmaTestDesigns, "GET", "/", token, ""); w.Code != 401 {
		t.Errorf("expired token: %d", w.Code)
	}

	for range figmaMaxFailures {
		figmaPlugin.exchange("NOPE")
	}
	good := pair("firstapp")
	if w := figmaCall(figmaPluginAPI("POST", handleFigmaPluginPair), "POST", "/", "", `{"code":"`+good+`"}`); w.Code != 429 {
		t.Errorf("guessing is not limited: %d", w.Code)
	}
}

func TestFigmaPluginCORSAndAuthExemption(t *testing.T) {
	w := figmaCall(figmaTestResult, "OPTIONS", "/", "", "")
	if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Authorization") ||
		w.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("preflight: %d %v", w.Code, w.Header())
	}
	if w := figmaCall(figmaTestResult, "GET", "/", "", ""); w.Code != 405 {
		t.Errorf("method: %d", w.Code)
	}
	for path, public := range map[string]bool{
		"/api/v1/figma/pair": true, "/api/v1/figma/designs": true, "/api/v1/figma/result": true,
		"/api/figma/pair": false, "/api/figma/plugin.zip": false, "/api/v1/figma/other": false,
	} {
		if publicAuthPath(path) != public {
			t.Errorf("publicAuthPath(%s) = %v", path, !public)
		}
	}
}

func TestFigmaResult(t *testing.T) {
	figmaTestSetup(t)
	dir := figmaTestApp(t, "firstapp")
	code, _ := figmaPlugin.newCode("firstapp")
	token, _, _ := figmaPlugin.exchange(code)
	body := func(revision, id, png string) string {
		return `{"revision":` + revision + `,"screens":[{"id":"` + id + `","nodeId":"1:2","png":"` +
			base64.StdEncoding.EncodeToString([]byte(png)) + `"}]}`
	}
	// A link planted in the repository must be replaced, not followed.
	victim := filepath.Join(WorkbenchDir, "firstapp", "victim")
	os.WriteFile(victim, []byte("keep"), 0644)
	os.Symlink(victim, filepath.Join(dir, "home.png"))

	for name, c := range map[string]struct {
		id, body string
		status   int
	}{
		"old revision":   {"shop", body("1", "home", figmaTestPNG), 409},
		"unknown screen": {"shop", body("2", "other", figmaTestPNG), 400},
		"path as screen": {"shop", body("2", "../../x", figmaTestPNG), 400},
		"not a png":      {"shop", body("2", "home", "<svg>"), 400},
		"no screens":     {"shop", `{"revision":2}`, 400},
		"not json":       {"shop", "x", 400},
		"path as design": {"../design/shop", body("2", "home", figmaTestPNG), 404},
	} {
		if w := figmaCall(figmaTestResult, "POST", "/?id="+c.id, token, c.body); w.Code != c.status {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "result.json")); err == nil {
		t.Fatal("a refused result was saved")
	}
	if w := figmaCall(figmaTestResult, "POST", "/?id=shop", token, body("2", "home", figmaTestPNG)); w.Code != 200 {
		t.Fatalf("result: %d %s", w.Code, w.Body)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "home.png")); string(got) != figmaTestPNG {
		t.Errorf("home.png = %q", got)
	}
	if got, _ := os.ReadFile(victim); string(got) != "keep" {
		t.Error("wrote through a symbolic link")
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "result.json")); !strings.Contains(string(got), `"revision": 2`) {
		t.Errorf("result.json = %s", got)
	}

	if got, _ := os.ReadFile(filepath.Join(dir, "result.json")); strings.Contains(string(got), "url") {
		t.Errorf("link without a file key: %s", got)
	}
	for key, link := range map[string]string{
		"AbC123":     "https://www.figma.com/design/AbC123?node-id=1-2",
		"x/../evil?": "",
	} {
		sent := strings.Replace(body("2", "home", figmaTestPNG), "{", `{"fileKey":"`+key+`",`, 1)
		if w := figmaCall(figmaTestResult, "POST", "/?id=shop", token, sent); w.Code != 200 {
			t.Fatalf("result with a key: %d %s", w.Code, w.Body)
		}
		var got struct{ URL string }
		data, _ := os.ReadFile(filepath.Join(dir, "result.json"))
		if json.Unmarshal(data, &got); got.URL != link {
			t.Errorf("url for %q = %q", key, got.URL)
		}
	}
	if w := figmaCall(figmaTestDesigns, "GET", "/", token, ""); !strings.Contains(w.Body.String(), `"drawn":true`) {
		t.Errorf("not listed as drawn: %s", w.Body)
	}

	// While Design mode adds screens nothing is drawn.
	designFile := filepath.Join(dir, "design.json")
	data, _ := os.ReadFile(designFile)
	os.WriteFile(designFile, bytes.Replace(data, []byte("{"), []byte(`{"draft":true,`), 1), 0644)
	if w := figmaCall(figmaTestDesigns, "GET", "/?id=shop", token, ""); w.Code != 409 {
		t.Errorf("draft: %d", w.Code)
	}
	if w := figmaCall(figmaTestResult, "POST", "/?id=shop", token, body("2", "home", figmaTestPNG)); w.Code != 409 {
		t.Errorf("result of a draft: %d", w.Code)
	}

	// A design folder that is itself a link is not a prototype.
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "design.json"), []byte(`{"version":1,"screens":[{"id":"a"}]}`), 0644)
	os.Symlink(outside, filepath.Join(filepath.Dir(dir), "linked"))
	if w := figmaCall(figmaTestDesigns, "GET", "/?id=linked", token, ""); w.Code != 404 {
		t.Errorf("linked design: %d", w.Code)
	}
}

func TestFigmaPluginZipIsMadeForThisServer(t *testing.T) {
	r := httptest.NewRequest("GET", "http://trustant.miniops.me:8910/api/figma/plugin.zip", nil)
	w := httptest.NewRecorder()
	handleFigmaPluginZip(w, r)
	archive, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, file := range archive.File {
		reader, _ := file.Open()
		data, _ := io.ReadAll(reader)
		files[filepath.Base(file.Name)] = string(data)
	}
	var manifest struct {
		Main, UI      string
		NetworkAccess struct{ AllowedDomains []string }
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &manifest); err != nil {
		t.Fatal(err)
	}
	const origin = "http://trustant.miniops.me:8910"
	if d := manifest.NetworkAccess.AllowedDomains; len(d) != 1 || d[0] != origin {
		t.Errorf("allowedDomains = %v", d)
	}
	if files[manifest.Main] == "" || !strings.Contains(files[manifest.UI], `const SERVER = "`+origin+`";`) {
		t.Errorf("plugin files: %d", len(files))
	}
}
