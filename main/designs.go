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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	"math"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// The Figma designs imported into an application, for the Designs tab
// (spec/355-figma-import.md). design/<file>/ holds design.json and, for each
// frame, a picture (.png) and a description (.md), plus the illustrations of the
// frames in assets/ (figma_art.go). The folder is application
// content, which a pulled repository can fill with anything: os.Root keeps
// every path inside the checkout, links are not followed, and ids and Figma
// keys are checked before use.

const (
	designJSONMax  = 1 << 20
	designFilesMax = 100
	designBodyMax  = 64 << 10
)

var (
	designIDPattern  = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
	designSlugCut    = regexp.MustCompile(`[^a-z0-9]+`)
	designWriteMutex sync.Mutex // one import writes at a time
)

type designFrame struct {
	ID     string `json:"id"`
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// The illustrations saved in assets/.
	Assets []designAsset `json:"assets,omitempty"`
}

type designFile struct {
	Version    int           `json:"version"`
	ID         string        `json:"id,omitempty"` // the folder; not stored
	Name       string        `json:"name"`
	Key        string        `json:"key"`
	ImportedAt string        `json:"importedAt"`
	Frames     []designFrame `json:"frames"`
}

func designSlug(name, fallback string, max int) string {
	slug := strings.Trim(designSlugCut.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(slug) > max {
		slug = strings.Trim(slug[:max], "-")
	}
	if slug == "" {
		return fallback
	}
	return slug
}

// designFolder refuses a design folder reached through a link.
func designFolder(root *os.Root, file string) error {
	if !designIDPattern.MatchString(file) {
		return errors.New("invalid design file")
	}
	for _, name := range []string{"design", path.Join("design", file)} {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New(name + " is not a folder")
		}
	}
	return nil
}

func readDesignFileBytes(root *os.Root, name string, max int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > max {
		return nil, errors.New(name + " is not a file, or is too large")
	}
	return root.ReadFile(name)
}

// readDesignFile reads one design.json and keeps only the frames that can be
// used safely.
func readDesignFile(root *os.Root, file string) (*designFile, error) {
	if err := designFolder(root, file); err != nil {
		return nil, err
	}
	data, err := readDesignFileBytes(root, path.Join("design", file, "design.json"), designJSONMax)
	if err != nil {
		return nil, err
	}
	var design designFile
	if err := json.Unmarshal(data, &design); err != nil {
		return nil, err
	}
	if design.Version != 1 || !figmaKeyPattern.MatchString(design.Key) {
		return nil, errors.New("not a list of imported designs")
	}
	design.ID = file
	seen := map[string]bool{}
	frames := []designFrame{}
	for _, frame := range design.Frames {
		if designIDPattern.MatchString(frame.ID) && figmaNodePattern.MatchString(frame.NodeID) && !seen[frame.ID] && !seen[frame.NodeID] {
			seen[frame.ID], seen[frame.NodeID] = true, true
			frame.Assets = safeDesignAssets(frame.Assets)
			frames = append(frames, frame)
		}
	}
	design.Frames = frames
	return &design, nil
}

// listDesignFiles returns the imported files, the last imported first. One that
// cannot be read is left out, so it does not hide the others.
func listDesignFiles(root *os.Root) []*designFile {
	files := []*designFile{}
	entries, _ := fs.ReadDir(root.FS(), "design")
	for _, entry := range entries {
		if len(files) == designFilesMax {
			break
		}
		if file, err := readDesignFile(root, entry.Name()); err == nil && len(file.Frames) > 0 {
			files = append(files, file)
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].ImportedAt > files[j].ImportedAt })
	return files
}

// writeDesignFile replaces a file in one step.
func writeDesignFile(root *os.Root, name string, data []byte) error {
	temporary := name + ".tmp"
	if err := root.RemoveAll(temporary); err != nil {
		return err
	}
	if err := root.WriteFile(temporary, data, 0644); err != nil {
		return err
	}
	return root.Rename(temporary, name)
}

func writeDesignJSON(root *os.Root, design *designFile) error {
	stored := *design
	stored.ID = ""
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	return writeDesignFile(root, path.Join("design", design.ID, "design.json"), append(data, '\n'))
}

type designImport struct {
	File     string   `json:"file"`
	Imported []string `json:"imported"`
	Problems []string `json:"problems"`
	// How many illustrations the imported frames have.
	Illustrations int `json:"illustrations"`
}

// importDesigns adds or replaces frames of a Figma file. file is the folder of
// an earlier import, or empty to use the one of this key.
func importDesigns(r *http.Request, root *os.Root, token, key, file string, ids []string) (*designImport, error) {
	designs := map[string]*figmaDesign{}
	name := ""
	var failed error
	for start := 0; start < len(ids); start += figmaMaxFrames {
		batch := ids[start:min(start+figmaMaxFrames, len(ids))]
		var err error
		if figmaLimited(failed) {
			err = failed // asking again would only make the wait longer
		} else {
			var found string
			var part map[string]*figmaDesign
			if found, part, err = fetchFigmaDesigns(r.Context(), token, key, batch); err == nil {
				name = firstRunes(found, 200)
				maps.Copy(designs, part)
				continue
			}
		}
		// The frames of the other batches are saved all the same.
		failed = err
		for _, id := range batch {
			designs[id] = &figmaDesign{problem: figmaProblem(err)}
		}
	}
	if failed != nil && !figmaAnyPicture(designs) {
		return nil, failed
	}
	readFigmaArt(r.Context(), token, key, designs, failed)

	designWriteMutex.Lock()
	defer designWriteMutex.Unlock()
	if file == "" {
		file = designSlug(name, "figma", 40) + "-" + strings.ToLower(key[:8])
		// A file renamed in Figma stays in its folder.
		for _, known := range listDesignFiles(root) {
			if known.Key == key {
				file = known.ID
			}
		}
	}
	if err := root.MkdirAll(path.Join("design", file), 0755); err != nil {
		return nil, err
	}
	if err := designFolder(root, file); err != nil {
		return nil, err
	}
	design, err := readDesignFile(root, file)
	if err != nil {
		design = &designFile{ID: file}
	}
	design.Version, design.Name, design.Key = 1, name, key
	design.ImportedAt = time.Now().UTC().Format(time.RFC3339Nano)

	result := &designImport{File: file, Imported: []string{}, Problems: []string{}}
	taken, position, names := map[string]bool{}, map[string]int{}, map[string]string{}
	for i, frame := range design.Frames {
		taken[frame.ID], position[frame.NodeID], names[frame.NodeID] = true, i, frame.Name
	}
	var ready []int
	for _, id := range ids {
		found := designs[id]
		if found.problem != "" {
			label := names[id]
			if label == "" && found.node != nil {
				label = found.node.Name
			}
			if label == "" {
				label = id
			}
			result.Problems = append(result.Problems, label+": "+found.problem)
			continue
		}
		at, known := position[id]
		if !known {
			slug := designSlug(found.node.Name, "frame", 50)
			unique := slug
			for n := 2; taken[unique]; n++ {
				unique = fmt.Sprintf("%s-%d", slug, n)
			}
			taken[unique] = true
			at = len(design.Frames)
			position[id] = at
			design.Frames = append(design.Frames, designFrame{ID: unique, NodeID: id})
		}
		frame := &design.Frames[at]
		frame.Name = firstRunes(found.node.Name, 200)
		if box := found.node.AbsoluteBoundingBox; box != nil {
			frame.Width, frame.Height = int(math.Round(box.Width)), int(math.Round(box.Height))
		}
		names[id] = frame.Name
		ready = append(ready, at)
	}
	if len(ready) == 0 {
		return nil, figmaUpstream("Nothing was imported. %s", strings.Join(result.Problems, "; "))
	}
	before := designAssetFiles(design)
	for _, at := range ready {
		frame := &design.Frames[at]
		found := designs[frame.NodeID]
		base := path.Join("design", file, frame.ID)
		source := fmt.Sprintf("https://www.figma.com/design/%s?node-id=%s", key, strings.ReplaceAll(frame.NodeID, ":", "-"))
		art, missing, err := saveFigmaArt(root, file, frame, found)
		if err != nil {
			return nil, err
		}
		if missing != "" {
			result.Problems = append(result.Problems, frame.Name+": "+missing)
		}
		result.Illustrations += len(frame.Assets)
		list := listFigmaArt(found, art)
		text := fmt.Sprintf("# %s\n\nFigma design, imported from %s. Picture: %s.png\n\n%sOne line per layer: type, name, size and position in the frame, style.\n\n%s",
			strings.Join(strings.Fields(frame.Name), " "), source, frame.ID, list,
			describeFigma(found.node, names, art, figmaMaxDescription-len([]rune(list))))
		if err := writeDesignFile(root, base+".png", found.picture); err != nil {
			return nil, err
		}
		if err := writeDesignFile(root, base+".md", []byte(text)); err != nil {
			return nil, err
		}
		result.Imported = append(result.Imported, frame.ID)
	}
	if err := writeDesignJSON(root, design); err != nil {
		return nil, err
	}
	removeUnusedDesignAssets(root, design, before)
	return result, nil
}

// deleteDesigns removes one frame, or every one, of a file: only the files that
// an import wrote.
func deleteDesigns(root *os.Root, file, frame string) error {
	designWriteMutex.Lock()
	defer designWriteMutex.Unlock()
	design, err := readDesignFile(root, file)
	if err != nil {
		return fs.ErrNotExist
	}
	kept := []designFrame{}
	var gone []string
	for _, f := range design.Frames {
		if frame == "" || f.ID == frame {
			gone = append(gone, f.ID)
		} else {
			kept = append(kept, f)
		}
	}
	if len(gone) == 0 {
		return fs.ErrNotExist
	}
	folder := path.Join("design", file)
	assets := designAssetFiles(design)
	design.Frames = kept
	if len(kept) > 0 {
		err = writeDesignJSON(root, design)
	} else {
		err = root.Remove(path.Join(folder, "design.json"))
	}
	if err != nil {
		return err
	}
	for _, id := range gone {
		for _, extension := range []string{".png", ".md"} {
			if err := root.Remove(path.Join(folder, id+extension)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	removeUnusedDesignAssets(root, design, assets)
	if len(kept) == 0 {
		// Fails, as it should, when the user put something else there.
		root.Remove(folder)
	}
	return nil
}

func serveDesignPicture(w http.ResponseWriter, r *http.Request, root *os.Root, file, picture string) {
	id, isPNG := strings.CutSuffix(picture, ".png")
	name := path.Join("design", file, picture)
	if !isPNG || !designIDPattern.MatchString(id) || designFolder(root, file) != nil {
		http.NotFound(w, r)
		return
	}
	data, err := readDesignFileBytes(root, name, figmaMaxPicture)
	if err != nil || !bytes.HasPrefix(data, pngSignature) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	serveDesignETag(w, r, data)
}

// serveDesignETag answers 304 to a client that already has the same content.
func serveDesignETag(w http.ResponseWriter, r *http.Request, body []byte) {
	sum := sha256.Sum256(body)
	tag := `"` + hex.EncodeToString(sum[:16]) + `"`
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", "private, no-cache")
	if r.Header.Get("If-None-Match") == tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Write(body)
}

// handleDesigns handles /api/designs/<app>...: the list, the pictures, and
// importing, refreshing and removing designs.
func handleDesigns(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/designs/"), "/")
	app := parts[0]
	if !namePattern.MatchString(app) {
		writeJSONError(w, http.StatusBadRequest, "Invalid application name")
		return
	}
	dir, err := canonicalWorkbenchPath(app)
	var root *os.Root
	if err == nil {
		root, err = os.OpenRoot(dir)
	}
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "The application is not open")
		return
	}
	defer root.Close()

	fail := func(err error) {
		var known *figmaError
		switch {
		case errors.As(err, &known):
			writeJSONError(w, known.status, known.message)
		case errors.Is(err, fs.ErrNotExist):
			writeJSONError(w, http.StatusNotFound, "This design is no longer in the application")
		default:
			log.Printf("designs of %s: %v", app, err)
			writeJSONError(w, http.StatusInternalServerError, "The designs could not be saved in the application")
		}
	}
	action := ""
	if len(parts) == 2 {
		action = parts[1]
	}

	switch {
	case r.Method == http.MethodGet && len(parts) == 1:
		body, err := json.Marshal(map[string]any{"token": hasFigmaToken(), "files": listDesignFiles(root)})
		if err != nil {
			fail(err)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		serveDesignETag(w, r, body)

	case r.Method == http.MethodGet && len(parts) == 3:
		serveDesignPicture(w, r, root, parts[1], parts[2])

	case r.Method == http.MethodDelete && (len(parts) == 2 || len(parts) == 3):
		frame := ""
		if len(parts) == 3 {
			if frame = parts[2]; frame == "" {
				fail(fs.ErrNotExist)
				return
			}
		}
		if err := deleteDesigns(root, parts[1], frame); err != nil {
			fail(err)
			return
		}
		writeJSON(w, map[string]any{"ok": true})

	case r.Method == http.MethodPost && (action == "frames" || action == "import" || len(parts) == 3 && parts[2] == "refresh"):
		token := readFigmaToken()
		if token == "" {
			fail(figmaBadRequest("Add a Figma token in Configure first."))
			return
		}
		if action == "" {
			design, err := readDesignFile(root, parts[1])
			if err != nil || len(design.Frames) == 0 {
				fail(fs.ErrNotExist)
				return
			}
			var ids []string
			for _, frame := range design.Frames {
				ids = append(ids, frame.NodeID)
			}
			result, err := importDesigns(r, root, token, design.Key, design.ID, ids)
			if err != nil {
				fail(err)
				return
			}
			writeJSON(w, result)
			return
		}
		var req struct {
			Link    string   `json:"link"`
			NodeIDs []string `json:"nodeIds"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, designBodyMax)).Decode(&req); err != nil {
			fail(figmaBadRequest("Invalid request"))
			return
		}
		if action == "frames" {
			name, frames, err := listFigmaFrames(r.Context(), token, req.Link)
			if err != nil {
				fail(err)
				return
			}
			writeJSON(w, map[string]any{"name": name, "frames": frames})
			return
		}
		key, _, err := parseFigmaLink(req.Link)
		if err != nil {
			fail(err)
			return
		}
		seen := map[string]bool{}
		var ids []string
		for _, id := range req.NodeIDs {
			if !figmaNodePattern.MatchString(id) {
				fail(figmaBadRequest("Invalid frame"))
				return
			}
			if !seen[id] {
				seen[id] = true
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 || len(ids) > figmaMaxFrames {
			fail(figmaBadRequest("Choose from 1 to %d frames", figmaMaxFrames))
			return
		}
		result, err := importDesigns(r, root, token, key, "", ids)
		if err != nil {
			fail(err)
			return
		}
		writeJSON(w, result)

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
	}
}
