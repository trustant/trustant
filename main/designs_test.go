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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDesigns(t *testing.T) {
	previous := WorkbenchDir
	WorkbenchDir = t.TempDir()
	t.Cleanup(func() { WorkbenchDir = previous })
	designs := filepath.Join(WorkbenchDir, "candyshop", "design")
	page := func(updated string) string {
		return `{"version":1,"id":"other","name":"Shop","revision":2,"updatedAt":"` + updated + `","screens":[{"id":"home","children":[]}]}`
	}
	put := func(name, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(method, app, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "/api/designs/x", nil)
		r.URL.Path = "/api/designs/" + app
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		w := httptest.NewRecorder()
		handleDesigns(w, r)
		return w
	}

	os.MkdirAll(filepath.Dir(designs), 0755)
	if w := get("GET", "candyshop", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"pages":[]}` {
		t.Errorf("no designs: %d %s", w.Code, w.Body)
	}

	put(filepath.Join(designs, "first", "design.json"), page("2026-01-01"))
	put(filepath.Join(designs, "second", "design.json"), page("2026-01-02"))
	// None of these is a page, and none hides the good ones.
	put(filepath.Join(designs, "broken", "design.json"), "{")
	put(filepath.Join(designs, "newer", "design.json"), `{"version":2,"screens":[{}]}`)
	put(filepath.Join(designs, "Bad Name", "design.json"), page("2026-01-03"))
	outside := t.TempDir()
	put(filepath.Join(outside, "design.json"), page("2026-01-03"))
	os.Symlink(outside, filepath.Join(designs, "linked"))
	os.MkdirAll(filepath.Join(designs, "file-link"), 0755)
	os.Symlink(filepath.Join(outside, "design.json"), filepath.Join(designs, "file-link", "design.json"))

	w := get("GET", "candyshop", "")
	var got struct{ Pages []designPage }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Pages) != 2 || got.Pages[0].ID != "second" || got.Pages[1].ID != "first" || len(got.Pages[0].Screens) != 1 {
		t.Fatalf("pages: %s", w.Body)
	}
	tag := w.Header().Get("ETag")
	if w := get("GET", "candyshop", tag); tag == "" || w.Code != 304 || w.Body.Len() != 0 {
		t.Errorf("unchanged: %d %s", w.Code, w.Body)
	}
	put(filepath.Join(designs, "first", "design.json"), page("2026-01-04"))
	if w := get("GET", "candyshop", tag); w.Code != 200 {
		t.Errorf("changed: %d", w.Code)
	}

	for app, status := range map[string]int{"missing": 404, "../candyshop": 400, "candyshop/design": 400, "": 400} {
		if w := get("GET", app, ""); w.Code != status {
			t.Errorf("%q: %d", app, w.Code)
		}
	}
	if w := get("POST", "candyshop", ""); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", w.Code)
	}
	if publicAuthPath("/api/designs/candyshop") {
		t.Error("the designs must need a session")
	}
}
