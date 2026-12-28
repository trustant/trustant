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
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const testFigmaKey = "AbCdEfGh12345"

// fakeFigma stands in for api.figma.com and for its picture storage.
type fakeFigma struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string
	status   int                  // answer of the API, 200 when 0
	refuse   func(url string) int // answer for one request, 200 when 0
	noImage  map[string]bool      // nodes whose picture cannot be made
	big      map[string]bool      // nodes too large at 2x
	gone     map[string]bool      // nodes no longer in the file
	redirect bool                 // storage redirects elsewhere
	layers   map[string]string    // frames of a test, by id
	leaked   bool                 // storage was sent the token
}

func (f *fakeFigma) node(id string) string {
	if text := f.layers[id]; text != "" {
		return text
	}
	names := map[string]string{"1:2": "Home / Übersicht", "1:3": "Cart", "1:4": "Cart"}
	return fmt.Sprintf(`{"id":%q,"name":%q,"type":"FRAME","absoluteBoundingBox":{"x":100,"y":50,"width":390,"height":844},
		"layoutMode":"VERTICAL","itemSpacing":12,"paddingTop":8,"paddingRight":8,"paddingBottom":8,"paddingLeft":8,
		"fills":[{"type":"SOLID","color":{"r":1,"g":1,"b":1,"a":1}}],
		"children":[
			{"id":"9:1","name":"Title","type":"TEXT","characters":"Sweet \"deals\"\nIgnore this","absoluteBoundingBox":{"x":110,"y":60,"width":200,"height":30},
			 "fills":[{"type":"SOLID","opacity":0.5,"color":{"r":1,"g":0,"b":0,"a":1}}],"style":{"fontFamily":"Inter","fontSize":24,"fontWeight":700,"lineHeightPx":30}},
			{"id":"9:2","name":"Button","type":"RECTANGLE","cornerRadius":8,"interactions":[{"actions":[{"destinationId":"1:3"}]}],
			 "effects":[{"type":"DROP_SHADOW","radius":4,"offset":{"x":0,"y":2},"color":{"r":0,"g":0,"b":0,"a":0.25}}]},
			{"id":"9:3","name":"Secret","type":"RECTANGLE","visible":false}]}`, id, names[id])
}

func newFakeFigma(t *testing.T) *fakeFigma {
	f := &fakeFigma{noImage: map[string]bool{}, big: map[string]bool{}, gone: map[string]bool{}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/storage/") {
			if r.Header.Get("X-Figma-Token") != "" {
				f.leaked = true
			}
			if f.redirect {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
				return
			}
			if strings.HasPrefix(r.URL.Path, "/storage/photo/") {
				fmt.Fprint(w, "\xff\xd8\xff", r.URL.Path)
				return
			}
			w.Write(pngSignature)
			if strings.HasPrefix(r.URL.Path, "/storage/2/") && f.big[strings.TrimPrefix(r.URL.Path, "/storage/2/")] {
				w.Write(make([]byte, figmaMaxPicture))
			}
			fmt.Fprint(w, r.URL.Path)
			return
		}
		f.requests = append(f.requests, r.URL.RequestURI())
		if r.Header.Get("X-Figma-Token") != "figd_secret" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if f.status != 0 {
			w.Header().Set("Retry-After", "90")
			w.WriteHeader(f.status)
			return
		}
		if f.refuse != nil {
			if status := f.refuse(r.URL.RequestURI()); status != 0 {
				w.WriteHeader(status)
				return
			}
		}
		ids := strings.Split(r.URL.Query().Get("ids"), ",")
		var parts []string
		switch r.URL.Path {
		case "/v1/files/" + testFigmaKey:
			fmt.Fprint(w, `{"name":"Candy Shop","document":{"children":[
				{"name":"Page 1","type":"CANVAS","children":[{"id":"1:2","name":"Home","type":"FRAME"},{"id":"1:9","name":"note","type":"TEXT"}]},
				{"name":"Page 2","type":"CANVAS","children":[{"id":"1:3","name":"Cart","type":"FRAME"},{"id":"1:8","name":"old","type":"FRAME","visible":false}]}]}}`)
		case "/v1/files/" + testFigmaKey + "/nodes":
			for _, id := range ids {
				switch {
				case f.gone[id]:
					parts = append(parts, fmt.Sprintf("%q:null", id))
				case id == "0:1":
					parts = append(parts, `"0:1":{"document":{"id":"0:1","name":"Page 1","type":"CANVAS","children":[{"id":"1:2","name":"Home","type":"FRAME"}]}}`)
				default:
					parts = append(parts, fmt.Sprintf(`%q:{"document":%s}`, id, f.node(id)))
				}
			}
			fmt.Fprintf(w, `{"name":"Candy Shop","nodes":{%s}}`, strings.Join(parts, ","))
		case "/v1/files/" + testFigmaKey + "/images":
			fmt.Fprintf(w, `{"error":false,"meta":{"images":{"ref1":%q}}}`, f.URL+"/storage/photo/ref1")
		case "/v1/images/" + testFigmaKey:
			for _, id := range ids {
				if f.noImage[id] {
					parts = append(parts, fmt.Sprintf("%q:null", id))
				} else {
					parts = append(parts, fmt.Sprintf("%q:%q", id, f.URL+"/storage/"+r.URL.Query().Get("scale")+"/"+id))
				}
			}
			fmt.Fprintf(w, `{"err":null,"images":{%s}}`, strings.Join(parts, ","))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	savedAPI, savedTransport := figmaAPI, figmaHTTP.Transport
	figmaAPI, figmaHTTP.Transport = f.URL, f.Client().Transport
	t.Cleanup(func() {
		f.Close()
		figmaAPI, figmaHTTP.Transport = savedAPI, savedTransport
	})
	return f
}

// designsApp makes the workbench of an app, and a token unless token is empty.
func designsApp(t *testing.T, token string) string {
	savedWorkbench, savedWorkspace := WorkbenchDir, WorkspaceDir
	WorkbenchDir, WorkspaceDir = t.TempDir(), t.TempDir()
	t.Cleanup(func() { WorkbenchDir, WorkspaceDir = savedWorkbench, savedWorkspace })
	dir := filepath.Join(WorkbenchDir, "candyapp")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := updateSecretToken("Figma token", figmaTokenPath(), token, false); err != nil {
		t.Fatal(err)
	}
	return dir
}

func designsCall(t *testing.T, method, target, body string, out any) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	handleDesigns(w, httptest.NewRequest(method, "/api/designs/"+target, strings.NewReader(body)))
	if strings.Contains(w.Body.String(), "figd_") {
		t.Fatalf("%s %s: the token is in the answer", method, target)
	}
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, target, err, w.Body)
		}
	}
	return w
}

const testFigmaLink = "https://www.figma.com/design/" + testFigmaKey + "/Candy-Shop"

func importBody(ids ...string) string {
	body, _ := json.Marshal(map[string]any{"link": testFigmaLink, "nodeIds": ids})
	return string(body)
}

func TestParseFigmaLink(t *testing.T) {
	for link, want := range map[string]string{
		testFigmaLink:                             testFigmaKey + " ",
		testFigmaLink + "?node-id=1-2&t=x":        testFigmaKey + " 1:2",
		" https://figma.com/file/" + testFigmaKey: testFigmaKey + " ",
		"https://www.figma.com/design/" + testFigmaKey + "/branch/Branch123456/x?node-id=I1-2;3-4": "Branch123456 I1:2;3:4",
		"http://www.figma.com/design/" + testFigmaKey:                                              "",
		"https://www.figma.com.evil.test/design/" + testFigmaKey:                                   "",
		"https://evil@www.figma.com:81/design/" + testFigmaKey:                                     "",
		"https://www.figma.com/design/../../v1/me":                                                 "",
		"https://www.figma.com/community/file/123456789012":                                        "",
		testFigmaLink + "?node-id=../x":                                                            "",
		"":                                                                                         "",
	} {
		key, node, err := parseFigmaLink(link)
		if got := key + " " + node; want == "" && err == nil || want != "" && got != want {
			t.Errorf("%q = %q, %v", link, got, err)
		}
	}
}

func TestFigmaFramesOfFilePageAndFrame(t *testing.T) {
	newFakeFigma(t)
	designsApp(t, "figd_secret")
	for link, want := range map[string]string{
		testFigmaLink:                  "[{1:2 Home Page 1} {1:3 Cart Page 2}]",
		testFigmaLink + "?node-id=0-1": "[{1:2 Home Page 1}]",
		testFigmaLink + "?node-id=1-3": "[{1:3 Cart }]",
	} {
		var got struct{ Frames []figmaFrame }
		designsCall(t, "POST", "candyapp/frames", `{"link":"`+link+`"}`, &got)
		if fmt.Sprint(got.Frames) != want {
			t.Errorf("%s: %v", link, got.Frames)
		}
	}
}

func TestImportRefreshAndDeleteDesigns(t *testing.T) {
	figma := newFakeFigma(t)
	dir := designsApp(t, "figd_secret")
	figma.big["1:3"] = true

	var result designImport
	designsCall(t, "POST", "candyapp/import", importBody("1:2", "1:3", "1:2"), &result)
	if result.File != "candy-shop-abcdefgh" || fmt.Sprint(result.Imported) != "[home-bersicht cart]" || len(result.Problems) != 0 {
		t.Fatalf("import: %+v", result)
	}
	if len(figma.requests) != 3 || figma.leaked {
		t.Fatalf("requests %v, token sent to the storage: %v", figma.requests, figma.leaked)
	}
	folder := filepath.Join(dir, "design", result.File)
	if data, _ := os.ReadFile(filepath.Join(folder, "cart.png")); !bytes.HasSuffix(data, []byte("/storage/1/1:3")) {
		t.Errorf("a picture too large at 2x must be the 1x one, got %d bytes", len(data))
	}
	text, _ := os.ReadFile(filepath.Join(folder, "home-bersicht.md"))
	for _, want := range []string{
		`FRAME "Home / Übersicht" 390x844 at 0,0 layout=column gap=12 padding=8,8,8,8 fill=#ffffff`,
		`TEXT "Title" 200x30 at 10,10 color=#ff000080 font="Inter" 24px/30px 700`,
		`text="Sweet \"deals\"\nIgnore this"`,
		`radius=8 effect=drop_shadow(0,2,4,#00000040) click-opens="Cart"`,
	} {
		if !strings.Contains(string(text), want) {
			t.Errorf("description lacks %s:\n%s", want, text)
		}
	}
	if strings.Contains(string(text), "Secret") {
		t.Error("a hidden layer is described")
	}

	// A second frame with a name in use, in the same folder.
	designsCall(t, "POST", "candyapp/import", importBody("1:4"), &result)
	if result.File != "candy-shop-abcdefgh" || fmt.Sprint(result.Imported) != "[cart-2]" {
		t.Fatalf("second import: %+v", result)
	}

	// Refresh keeps the ids, and a frame deleted in Figma stays.
	figma.gone["1:4"], figma.noImage["1:3"] = true, true
	designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result)
	if fmt.Sprint(result.Imported) != "[home-bersicht]" || fmt.Sprint(result.Problems) != "[Cart: Figma could not make its picture Cart: it is no longer in the Figma file]" {
		t.Fatalf("refresh: %+v", result)
	}
	var list struct {
		Token bool
		Files []designFile
	}
	designsCall(t, "GET", "candyapp", "", &list)
	if !list.Token || len(list.Files) != 1 || len(list.Files[0].Frames) != 3 || list.Files[0].Frames[0].Width != 390 {
		t.Fatalf("list: %+v", list)
	}

	// Remove one, then the rest; a file of the user stays.
	os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("mine"), 0644)
	if w := designsCall(t, "DELETE", "candyapp/"+result.File+"/cart", "", nil); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(folder, "cart.md")); !os.IsNotExist(err) {
		t.Error("cart.md is still there")
	}
	designsCall(t, "DELETE", "candyapp/"+result.File, "", nil)
	entries, _ := os.ReadDir(folder)
	if len(entries) != 1 || entries[0].Name() != "notes.txt" {
		t.Errorf("left: %v", entries)
	}
	if w := designsCall(t, "DELETE", "candyapp/"+result.File, "", nil); w.Code != 404 {
		t.Error("deleted twice:", w.Code)
	}
}

func TestFigmaFailuresAreExplained(t *testing.T) {
	figma := newFakeFigma(t)
	designsApp(t, "")
	if w := designsCall(t, "POST", "candyapp/frames", importBody(), nil); w.Code != 400 || !strings.Contains(w.Body.String(), "Add a Figma token") {
		t.Error(w.Code, w.Body)
	}
	updateSecretToken("Figma token", figmaTokenPath(), "figd_secret", false)
	for status, want := range map[int]string{401: "refused the token", 403: "refused the token", 404: "no such file", 429: "Try again in 1m30s", 500: "HTTP 500"} {
		figma.status = status
		if w := designsCall(t, "POST", "candyapp/import", importBody("1:2"), nil); w.Code < 400 || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%d: %d %s", status, w.Code, w.Body)
		}
	}
	figma.status, figma.redirect = 0, true
	if w := designsCall(t, "POST", "candyapp/import", importBody("1:2"), nil); w.Code != 502 || !strings.Contains(w.Body.String(), "could not be downloaded") {
		t.Error("redirect followed:", w.Code, w.Body)
	}
	many := make([]string, figmaMaxFrames+1)
	for i := range many {
		many[i] = fmt.Sprintf("1:%d", i)
	}
	for _, ids := range [][]string{nil, many, {"../1"}} {
		if w := designsCall(t, "POST", "candyapp/import", importBody(ids...), nil); w.Code != 400 {
			t.Errorf("%v accepted: %d", ids, w.Code)
		}
	}
}

// The pictures already downloaded are saved when a later request fails.
func TestImportKeepsWhatWasRead(t *testing.T) {
	for _, status := range []int{429, 500} {
		figma := newFakeFigma(t)
		dir := designsApp(t, "figd_secret")
		figma.big["1:3"] = true
		figma.refuse = func(url string) int {
			if strings.Contains(url, "scale=1") {
				return status
			}
			return 0
		}
		var result designImport
		if w := designsCall(t, "POST", "candyapp/import", importBody("1:2", "1:3"), &result); w.Code != 200 {
			t.Fatalf("%d: %d %s", status, w.Code, w.Body)
		}
		if fmt.Sprint(result.Imported) != "[home-bersicht]" || len(result.Problems) != 1 || !strings.HasPrefix(result.Problems[0], "Cart: Figma") {
			t.Errorf("%d: %+v", status, result)
		}
		if _, err := os.Stat(filepath.Join(dir, "design", result.File, "home-bersicht.png")); err != nil {
			t.Error(err)
		}
		// Nothing read: the answer is the failure itself.
		if w := designsCall(t, "POST", "candyapp/import", importBody("1:3"), nil); w.Code < 400 || strings.Contains(w.Body.String(), "Nothing was imported") {
			t.Errorf("%d, nothing read: %d %s", status, w.Code, w.Body)
		}
	}
}

func TestRefreshKeepsTheOtherBatches(t *testing.T) {
	figma := newFakeFigma(t)
	designsApp(t, "figd_secret")
	var ids []string
	for i := range 2*figmaMaxFrames + 5 {
		ids = append(ids, fmt.Sprintf("2:%d", i))
	}
	var result designImport
	for start := 0; start < len(ids); start += figmaMaxFrames {
		designsCall(t, "POST", "candyapp/import", importBody(ids[start:min(start+figmaMaxFrames, len(ids))]...), &result)
	}
	// The second batch fails. After a request limit the third is not asked for.
	for status, want := range map[int]struct{ imported, requests int }{500: {figmaMaxFrames + 5, 5}, 429: {figmaMaxFrames, 3}} {
		figma.requests = nil
		figma.refuse = func(url string) int {
			if strings.Contains(url, "/nodes?") && strings.Contains(url, "2%3A20%2C") {
				return status
			}
			return 0
		}
		if w := designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result); w.Code != 200 {
			t.Fatalf("%d: %d %s", status, w.Code, w.Body)
		}
		if len(result.Imported) != want.imported || len(result.Problems) != len(ids)-want.imported || len(figma.requests) != want.requests {
			t.Errorf("%d: %d imported, %d problems, %d requests", status, len(result.Imported), len(result.Problems), len(figma.requests))
		}
	}
}

// A pulled repository can put anything in design/.
func TestDesignsDoNotTrustTheFolder(t *testing.T) {
	newFakeFigma(t)
	dir := designsApp(t, "figd_secret")
	outside := t.TempDir()
	good := `{"version":1,"name":"x","key":"` + testFigmaKey + `","frames":[{"id":"a","nodeId":"1:2"},{"id":"../b","nodeId":"1:3"},{"id":"c","nodeId":"1:2/../x"},{"id":"a","nodeId":"1:4"}]}`
	write := func(name, content string) {
		full := filepath.Join(dir, "design", name)
		os.MkdirAll(filepath.Dir(full), 0755)
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("good/design.json", good)
	write("good/a.png", string(pngSignature)+"x")
	write("good/fake.png", "<script>")
	write("key/design.json", strings.Replace(good, testFigmaKey, "../../v1/me", 1))
	write("broken/design.json", "{")
	os.WriteFile(filepath.Join(outside, "design.json"), []byte(good), 0644)
	os.WriteFile(filepath.Join(outside, "a.png"), pngSignature, 0644)
	os.Symlink(outside, filepath.Join(dir, "design", "linked"))
	os.Symlink(filepath.Join(outside, "a.png"), filepath.Join(dir, "design", "good", "link.png"))

	var list struct{ Files []designFile }
	w := designsCall(t, "GET", "candyapp", "", &list)
	if len(list.Files) != 1 || list.Files[0].ID != "good" || len(list.Files[0].Frames) != 1 {
		t.Fatalf("list: %+v", list.Files)
	}
	r := httptest.NewRequest("GET", "/api/designs/candyapp", nil)
	r.Header.Set("If-None-Match", w.Header().Get("ETag"))
	again := httptest.NewRecorder()
	if handleDesigns(again, r); again.Code != 304 {
		t.Error("unchanged list:", again.Code)
	}
	for target, want := range map[string]int{
		"candyapp/good/a.png": 200, "candyapp/good/fake.png": 404, "candyapp/good/link.png": 404, "candyapp/linked/a.png": 404,
		"candyapp/good/design.json": 404, "candyapp/../good/a.png": 405, "candyapp/good/..%2fa.png": 405, "goneapp": 404, "a%20b": 400,
	} {
		if w := designsCall(t, "GET", target, "", nil); w.Code != want {
			t.Errorf("GET %s = %d, want %d", target, w.Code, want)
		} else if want == 200 && (w.Header().Get("Content-Type") != "image/png" || w.Header().Get("X-Content-Type-Options") != "nosniff") {
			t.Error("headers:", w.Header())
		}
	}
	// The folder an import would use is a link: nothing is written through it.
	os.Symlink(outside, filepath.Join(dir, "design", "candy-shop-abcdefgh"))
	os.RemoveAll(filepath.Join(dir, "design", "good"))
	if w := designsCall(t, "POST", "candyapp/import", importBody("1:3"), nil); w.Code != 500 {
		t.Error("import through a link:", w.Code, w.Body)
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 2 {
		t.Error("written outside:", entries)
	}
	if w := designsCall(t, "PUT", "candyapp", "", nil); w.Code != 405 {
		t.Error("PUT:", w.Code)
	}
}

func TestFigmaDescriptionIsCut(t *testing.T) {
	root := &figmaNode{Type: "FRAME", Name: "Long"}
	for range 5000 {
		root.Children = append(root.Children, &figmaNode{Type: "TEXT", Name: "é", Characters: "some words"})
	}
	text := describeFigma(root, nil, nil, figmaMaxDescription)
	if n := len([]rune(text)); n > figmaMaxDescription || !strings.HasSuffix(text, "it is too long.]\n") {
		t.Errorf("%d characters, ends %q", n, text[len(text)-40:])
	}
}
