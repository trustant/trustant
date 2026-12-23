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
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// Bridge to the Trustant Figma plugin (spec/343-figma-modes.md). Design mode
// saves prototypes in the application, design/<id>/design.json; the plugin,
// running in the user's Figma, draws them and sends back a PNG per screen.
//
// The plugin has no browser session: its window has the origin "null". The user
// moves a one-time code from Trustant to the plugin, which exchanges it for a
// token good for the prototypes of that one application.

//go:embed figma-plugin
var figmaPluginFiles embed.FS

const (
	figmaCodeTTL        = 10 * time.Minute
	figmaTokenTTL       = 12 * time.Hour
	figmaMaxFailures    = 10 // wrong codes in one figmaCodeTTL
	figmaMaxResultBytes = 64 << 20
	figmaMaxPNGBytes    = 5 << 20
	figmaMaxDesignBytes = 2 << 20
	figmaCodeAlphabet   = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	figmaIDPattern      = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)
	figmaFileKeyPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,100}$`)
	figmaNodeIDPattern  = regexp.MustCompile(`^[0-9]{1,20}:[0-9]{1,20}$`)
)

type figmaGrant struct {
	app     string
	expires time.Time
}

// figmaBridge keeps codes and tokens in memory only: a restart of Trustant asks
// the user for a new code.
type figmaBridge struct {
	mu       sync.Mutex
	now      func() time.Time
	codes    map[string]figmaGrant
	tokens   map[[32]byte]figmaGrant
	failures []time.Time
}

func newFigmaBridge() *figmaBridge {
	return &figmaBridge{now: time.Now, codes: map[string]figmaGrant{}, tokens: map[[32]byte]figmaGrant{}}
}

var figmaPlugin = newFigmaBridge()

func (b *figmaBridge) expireLocked() {
	now := b.now()
	for code, grant := range b.codes {
		if !now.Before(grant.expires) {
			delete(b.codes, code)
		}
	}
	for token, grant := range b.tokens {
		if !now.Before(grant.expires) {
			delete(b.tokens, token)
		}
	}
	for len(b.failures) > 0 && now.Sub(b.failures[0]) >= figmaCodeTTL {
		b.failures = b.failures[1:]
	}
}

// newCode returns a code for app and drops the app's previous one.
func (b *figmaBridge) newCode(app string) (string, error) {
	random := make([]byte, 8)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	for i := range random {
		random[i] = figmaCodeAlphabet[int(random[i])%len(figmaCodeAlphabet)]
	}
	code := string(random)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	for old, grant := range b.codes {
		if grant.app == app {
			delete(b.codes, old)
		}
	}
	b.codes[code] = figmaGrant{app, b.now().Add(figmaCodeTTL)}
	return code, nil
}

var (
	errFigmaCode    = errors.New("Wrong or expired code. Get a new one in the Trustant chat.")
	errFigmaLimited = errors.New("Too many wrong codes. Try again in ten minutes.")
)

// exchange turns a code, once, into a token.
func (b *figmaBridge) exchange(code string) (token, app string, err error) {
	code = strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(code))
	random := make([]byte, 32)
	if _, err := rand.Read(random); err != nil {
		return "", "", err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	if len(b.failures) >= figmaMaxFailures {
		return "", "", errFigmaLimited
	}
	grant, ok := b.codes[code]
	if !ok {
		b.failures = append(b.failures, b.now())
		return "", "", errFigmaCode
	}
	delete(b.codes, code)
	token = base64.RawURLEncoding.EncodeToString(random)
	b.tokens[sha256.Sum256([]byte(token))] = figmaGrant{grant.app, b.now().Add(figmaTokenTTL)}
	return token, grant.app, nil
}

func (b *figmaBridge) appFor(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return "", false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expireLocked()
	grant, ok := b.tokens[sha256.Sum256([]byte(token))]
	return grant.app, ok
}

func writeFigmaJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func figmaError(w http.ResponseWriter, status int, message string) {
	writeFigmaJSON(w, status, map[string]string{"error": message})
}

// handleFigmaPairCode handles POST /api/figma/pair {name}: a code for the
// plugin, asked by the app page with the user's session.
func handleFigmaPairCode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		figmaError(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	root, err := openFigmaApp(req.Name)
	if err != nil {
		figmaError(w, http.StatusNotFound, "The application is not open")
		return
	}
	root.Close()
	code, err := figmaPlugin.newCode(req.Name)
	if err != nil {
		figmaError(w, http.StatusInternalServerError, "Failed to create a code")
		return
	}
	writeFigmaJSON(w, http.StatusOK, map[string]any{
		"code": code[:4] + "-" + code[4:], "expires_in": int(figmaCodeTTL.Seconds()),
	})
}

// handleFigmaPluginZip handles GET /api/figma/plugin.zip. Figma lets a plugin
// call only the origins in its manifest, so the zip is made for this server.
func handleFigmaPluginZip(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	_, _, protocol := parseHostname(r)
	if protocol != "https" {
		protocol = "http"
	}
	data, err := figmaPluginZip(protocol + "://" + r.Host)
	if err != nil {
		log.Printf("figma plugin: %s", err)
		http.Error(w, "Failed to prepare the plugin", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="trustant-figma-plugin.zip"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Write(data)
}

func figmaPluginZip(origin string) ([]byte, error) {
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	err := fs.WalkDir(figmaPluginFiles, "figma-plugin", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := figmaPluginFiles.ReadFile(name)
		if err != nil {
			return err
		}
		switch path.Base(name) {
		case "manifest.json":
			var manifest map[string]any
			if err := json.Unmarshal(data, &manifest); err != nil {
				return err
			}
			manifest["networkAccess"].(map[string]any)["allowedDomains"] = []string{origin}
			if data, err = json.MarshalIndent(manifest, "", "  "); err != nil {
				return err
			}
		case "ui.html":
			// Marshal escapes <, > and quotes, so the origin stays a string.
			quoted, err := json.Marshal(origin)
			if err != nil {
				return err
			}
			data = bytes.Replace(data, []byte(`"__TRUSTANT_SERVER__"`), quoted, 1)
		}
		file, err := archive.Create("trustant-figma-plugin/" + path.Base(name))
		if err != nil {
			return err
		}
		_, err = file.Write(data)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// figmaPluginAPI wraps the endpoints the plugin calls. "*" is what its null
// origin needs, and is safe: no cookie is read, only the bearer token.
func figmaPluginAPI(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", method)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			// Trustant is usually on the user's own machine or network.
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.Method != method {
			figmaError(w, http.StatusMethodNotAllowed, "Method not allowed")
			return
		}
		next(w, r)
	}
}

func handleFigmaPluginPair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		figmaError(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	token, app, err := figmaPlugin.exchange(req.Code)
	switch {
	case errors.Is(err, errFigmaLimited):
		figmaError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, errFigmaCode):
		figmaError(w, http.StatusUnauthorized, err.Error())
	case err != nil:
		figmaError(w, http.StatusInternalServerError, "Failed to connect")
	default:
		writeFigmaJSON(w, http.StatusOK, map[string]string{"token": token, "app": app})
	}
}

// openFigmaApp opens the checkout of an application. Paths below it go through
// os.Root, so a link in a pulled repository cannot lead outside.
func openFigmaApp(app string) (*os.Root, error) {
	if !namePattern.MatchString(app) {
		return nil, fmt.Errorf("invalid application name")
	}
	dir, err := canonicalWorkbenchPath(app)
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(dir)
}

type figmaDesign struct {
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Name      string `json:"name"`
	Revision  int    `json:"revision"`
	UpdatedAt string `json:"updatedAt"`
	// Draft: Design mode is still adding screens. Drawn: this revision is in Figma.
	Draft   bool `json:"draft,omitempty"`
	Drawn   bool `json:"drawn"`
	Screens []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"screens"`
}

// readFigmaDesign reads design/<id>/design.json; its folders must not be links.
func readFigmaDesign(root *os.Root, id string) (*figmaDesign, []byte, error) {
	if !figmaIDPattern.MatchString(id) {
		return nil, nil, fmt.Errorf("invalid prototype id")
	}
	dir := filepath.Join("design", id)
	for _, name := range []string{"design", dir} {
		if info, err := root.Lstat(name); err != nil || !info.IsDir() {
			return nil, nil, fmt.Errorf("no such prototype")
		}
	}
	name := filepath.Join(dir, "design.json")
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > figmaMaxDesignBytes {
		return nil, nil, fmt.Errorf("no such prototype")
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, nil, err
	}
	var design figmaDesign
	if err := json.Unmarshal(data, &design); err != nil || design.Version != 1 || len(design.Screens) == 0 {
		return nil, nil, fmt.Errorf("the prototype cannot be read")
	}
	design.ID = id
	design.Drawn = figmaDrawnRevision(root, dir) == design.Revision
	return &design, data, nil
}

func figmaDrawnRevision(root *os.Root, dir string) int {
	name := filepath.Join(dir, "result.json")
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || info.Size() > figmaMaxDesignBytes {
		return -1
	}
	result := struct {
		Revision int `json:"revision"`
	}{-1}
	if data, err := root.ReadFile(name); err != nil || json.Unmarshal(data, &result) != nil {
		return -1
	}
	return result.Revision
}

// withFigmaApp resolves the bearer token to its application.
func withFigmaApp(next func(http.ResponseWriter, *http.Request, string, *os.Root)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		app, ok := figmaPlugin.appFor(r)
		if !ok {
			figmaError(w, http.StatusUnauthorized, "Connect again with a new code from the Trustant chat.")
			return
		}
		root, err := openFigmaApp(app)
		if err != nil {
			figmaError(w, http.StatusNotFound, "The application is not open in Trustant")
			return
		}
		defer root.Close()
		next(w, r, app, root)
	}
}

// handleFigmaPluginDesigns lists the prototypes, or returns the one in ?id=.
func handleFigmaPluginDesigns(w http.ResponseWriter, r *http.Request, app string, root *os.Root) {
	if id := r.URL.Query().Get("id"); id != "" {
		design, data, err := readFigmaDesign(root, id)
		if err != nil {
			figmaError(w, http.StatusNotFound, err.Error())
			return
		}
		if design.Draft {
			figmaError(w, http.StatusConflict, "Trustant is still designing this prototype. Wait for it to finish.")
			return
		}
		writeFigmaJSON(w, http.StatusOK, json.RawMessage(data))
		return
	}
	designs := []*figmaDesign{}
	entries, _ := fs.ReadDir(root.FS(), "design")
	for _, entry := range entries {
		if design, _, err := readFigmaDesign(root, entry.Name()); err == nil {
			designs = append(designs, design)
		}
	}
	sort.SliceStable(designs, func(i, j int) bool { return designs[i].UpdatedAt > designs[j].UpdatedAt })
	writeFigmaJSON(w, http.StatusOK, map[string]any{"app": app, "designs": designs})
}

// handleFigmaPluginResult saves what the plugin drew: a PNG per screen and the
// Figma node ids. result.json goes last, so its revision vouches for the PNGs.
func handleFigmaPluginResult(w http.ResponseWriter, r *http.Request, app string, root *os.Root) {
	id := r.URL.Query().Get("id")
	design, _, err := readFigmaDesign(root, id)
	if err != nil {
		figmaError(w, http.StatusNotFound, err.Error())
		return
	}
	var req struct {
		Revision int    `json:"revision"`
		FileKey  string `json:"fileKey"`
		Screens  []struct {
			ID     string `json:"id"`
			NodeID string `json:"nodeId"`
			PNG    []byte `json:"png"`
		} `json:"screens"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, figmaMaxResultBytes)).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			figmaError(w, http.StatusRequestEntityTooLarge, "The pictures are too large")
			return
		}
		figmaError(w, http.StatusBadRequest, "Invalid JSON")
		return
	}
	if req.Revision != design.Revision || design.Draft {
		figmaError(w, http.StatusConflict, "The prototype changed in Trustant while it was drawn. Draw it again.")
		return
	}
	known := map[string]bool{}
	for _, screen := range design.Screens {
		known[screen.ID] = figmaIDPattern.MatchString(screen.ID)
	}
	type drawn struct {
		ID     string `json:"id"`
		NodeID string `json:"nodeId"`
	}
	result := struct {
		Revision int     `json:"revision"`
		DrawnAt  string  `json:"drawnAt"`
		URL      string  `json:"url,omitempty"`
		Screens  []drawn `json:"screens"`
	}{Revision: req.Revision, DrawnAt: time.Now().UTC().Format(time.RFC3339), Screens: []drawn{}}
	for _, screen := range req.Screens {
		if !known[screen.ID] || len(screen.NodeID) > 100 || len(screen.PNG) > figmaMaxPNGBytes ||
			!bytes.HasPrefix(screen.PNG, []byte("\x89PNG\r\n\x1a\n")) {
			figmaError(w, http.StatusBadRequest, "The plugin sent a screen that cannot be used")
			return
		}
		known[screen.ID] = false // each one once
		result.Screens = append(result.Screens, drawn{screen.ID, screen.NodeID})
	}
	if len(result.Screens) != len(design.Screens) {
		figmaError(w, http.StatusBadRequest, "The plugin did not send every screen")
		return
	}
	if figmaFileKeyPattern.MatchString(req.FileKey) {
		result.URL = "https://www.figma.com/design/" + req.FileKey
		if node := result.Screens[0].NodeID; figmaNodeIDPattern.MatchString(node) {
			result.URL += "?node-id=" + strings.Replace(node, ":", "-", 1)
		}
	}
	encoded, err := json.MarshalIndent(result, "", "  ")
	if err == nil {
		dir := filepath.Join("design", id)
		for _, screen := range req.Screens {
			if err = replaceInRoot(root, filepath.Join(dir, screen.ID+".png"), screen.PNG); err != nil {
				break
			}
		}
		if err == nil {
			err = replaceInRoot(root, filepath.Join(dir, "result.json"), append(encoded, '\n'))
		}
	}
	if err != nil {
		log.Printf("figma result for %s/%s: %s", app, id, err)
		figmaError(w, http.StatusInternalServerError, "Trustant could not save the pictures")
		return
	}
	log.Printf("figma: %s/%s revision %d drawn, %d screens", app, id, req.Revision, len(result.Screens))
	writeFigmaJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// replaceInRoot writes a new file and renames it into place, which replaces a
// link instead of writing through it.
func replaceInRoot(root *os.Root, name string, data []byte) error {
	temporary := name + ".tmp"
	root.Remove(temporary)
	file, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, bytes.NewReader(data))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = root.Rename(temporary, name)
	}
	if err != nil {
		root.Remove(temporary)
	}
	return err
}
