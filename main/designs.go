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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// The designs made in the chat's Design mode, for the Designs tab
// (spec/343-figma-modes.md). A page is design/<id>/design.json in the
// application; the designs on it are its screens. The folder is application
// content, which a pulled repository can fill with anything.

const (
	maxDesignBytes = 2 << 20
	maxDesignPages = 100
)

var designIDPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

type designPage struct {
	Version   int               `json:"version"`
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Revision  int               `json:"revision"`
	UpdatedAt string            `json:"updatedAt"`
	Screens   []json.RawMessage `json:"screens"`
}

// readDesignPage reads one page. Neither its folders nor the file may be links;
// os.Root keeps the path inside the checkout in any case.
func readDesignPage(root *os.Root, id string) (*designPage, error) {
	if !designIDPattern.MatchString(id) {
		return nil, errors.New("invalid page id")
	}
	dir := filepath.Join("design", id)
	for _, name := range []string{"design", dir} {
		if info, err := root.Lstat(name); err != nil || !info.IsDir() {
			return nil, errors.New("not a folder")
		}
	}
	name := filepath.Join(dir, "design.json")
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxDesignBytes {
		return nil, errors.New("not a file, or too large")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, err
	}
	var page designPage
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, err
	}
	if page.Version != 1 || len(page.Screens) == 0 {
		return nil, errors.New("not a page of designs")
	}
	page.ID = id
	return &page, nil
}

// listDesignPages returns the pages of a checkout, the last saved first. One
// that cannot be read is left out, so it does not hide the others.
func listDesignPages(root *os.Root) []*designPage {
	pages := []*designPage{}
	entries, _ := fs.ReadDir(root.FS(), "design")
	for _, entry := range entries {
		if len(pages) == maxDesignPages {
			break
		}
		if page, err := readDesignPage(root, entry.Name()); err == nil {
			pages = append(pages, page)
		}
	}
	sort.SliceStable(pages, func(i, j int) bool { return pages[i].UpdatedAt > pages[j].UpdatedAt })
	return pages
}

// handleDesigns handles GET /api/designs/<app>: every page with its designs.
// The tab polls it, so an unchanged answer is a 304.
func handleDesigns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	reply := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(value)
	}
	app := strings.TrimPrefix(r.URL.Path, "/api/designs/")
	if !namePattern.MatchString(app) {
		reply(http.StatusBadRequest, map[string]string{"error": "Invalid application name"})
		return
	}
	dir, err := canonicalWorkbenchPath(app)
	var root *os.Root
	if err == nil {
		root, err = os.OpenRoot(dir)
	}
	if err != nil {
		reply(http.StatusNotFound, map[string]string{"error": "The application is not open"})
		return
	}
	defer root.Close()
	body, err := json.Marshal(map[string]any{"pages": listDesignPages(root)})
	if err != nil {
		log.Printf("designs of %s: %s", app, err)
		reply(http.StatusInternalServerError, map[string]string{"error": "Failed to read the designs"})
		return
	}
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "no-cache")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(body)
}
