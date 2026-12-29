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
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func artNode(t *testing.T, text string) *figmaNode {
	t.Helper()
	var node figmaNode
	if err := json.Unmarshal([]byte(text), &node); err != nil {
		t.Fatal(err)
	}
	return &node
}

// layer is a layer of a test design, with its children after the options.
func layer(id, kind, name string, x, y, w, h int, options string, children ...string) string {
	return fmt.Sprintf(`{"id":%q,"type":%q,"name":%q,"absoluteBoundingBox":{"x":%d,"y":%d,"width":%d,"height":%d}%s,"children":[%s]}`,
		id, kind, name, x, y, w, h, options, strings.Join(children, ","))
}

const (
	photoFill = `,"fills":[{"type":"IMAGE","imageRef":"ref1","scaleMode":"FILL"}]`
	rowLayout = `,"layoutMode":"HORIZONTAL"`
	someText  = `,"characters":"words"`
)

func TestFindFigmaArt(t *testing.T) {
	text := layer("9:9", "TEXT", "t", 0, 0, 50, 20, someText)
	vector := func(id string, x, size int) string {
		return layer(id, "VECTOR", "v", x, 0, size, size, "")
	}
	photo := func(id string, x int) string { return layer(id, "RECTANGLE", "p", x, 0, 100, 100, photoFill) }
	for name, test := range map[string]struct {
		inside string
		want   string
	}{
		"a group of vectors is one":           {layer("2:1", "GROUP", "Rocket", 0, 0, 300, 200, "", vector("3:1", 0, 90), vector("3:2", 150, 90)), "2:1"},
		"with text it is taken apart":         {layer("2:1", "GROUP", "Card", 0, 0, 300, 200, "", vector("3:1", 0, 90), text), "3:1"},
		"a logo with text is whole":           {layer("2:1", "GROUP", "Shop logo", 0, 0, 90, 30, "", vector("3:1", 0, 24), text), "2:1"},
		"a list of logos is not":              {layer("2:1", "FRAME", "Logos", 0, 0, 900, 90, rowLayout, vector("3:1", 0, 90), vector("3:2", 100, 90)), "3:1 3:2"},
		"icons are left out":                  {vector("2:1", 0, 24), ""},
		"plain shapes are left out":           {layer("2:1", "RECTANGLE", "r", 0, 0, 300, 200, ""), ""},
		"unless marked for export":            {layer("2:1", "GROUP", "g", 0, 0, 300, 200, `,"exportSettings":[{"format":"PNG"}]`), "2:1"},
		"exported text is not a picture":      {layer("2:1", "GROUP", "g", 0, 0, 300, 200, `,"exportSettings":[{"format":"PNG"}]`, text), ""},
		"photos side by side are separate":    {layer("2:1", "GROUP", "g", 0, 0, 300, 200, "", photo("3:1", 0), photo("3:2", 150)), "3:1 3:2"},
		"overlapping photos are one":          {layer("2:1", "GROUP", "g", 0, 0, 300, 200, "", photo("3:1", 0), photo("3:2", 50)), "2:1"},
		"a photo behind text is background":   {layer("2:1", "FRAME", "Hero", 0, 0, 900, 400, photoFill, text, vector("3:1", 0, 90)), "bg2:1 3:1"},
		"hidden layers and masks are not":     {layer("2:1", "VECTOR", "v", 0, 0, 90, 90, `,"visible":false`) + "," + layer("2:2", "VECTOR", "v", 0, 0, 90, 90, `,"isMask":true`), ""},
		"hidden photos and text do not count": {layer("2:1", "GROUP", "g", 0, 0, 300, 200, `,"fills":[{"type":"IMAGE","visible":false}]`, layer("3:1", "TEXT", "t", 0, 0, 9, 9, someText+`,"visible":false`), vector("3:2", 0, 90)), "2:1"},
	} {
		root := artNode(t, layer("1:2", "FRAME", "Page", 0, 0, 1000, 2000, "", text, test.inside))
		found, leftOut := findFigmaArt(root)
		var got []string
		for _, art := range found {
			id := art.node.ID
			if art.fill != nil {
				id = "bg" + id
			}
			got = append(got, id)
		}
		if strings.Join(got, " ") != test.want || leftOut != 0 {
			t.Errorf("%s: %v, want %s", name, got, test.want)
		}
	}

	var many []string
	for i := range figmaMaxArt + 5 {
		many = append(many, vector(fmt.Sprintf("5:%d", i), 0, 100+i))
	}
	found, leftOut := findFigmaArt(artNode(t, layer("1:2", "FRAME", "Page", 0, 0, 1000, 2000, "", append(many, text)...)))
	if len(found) != figmaMaxArt || leftOut != 5 || found[0].node.ID != "5:5" {
		t.Errorf("%d found, %d left out", len(found), leftOut)
	}
}

func TestImportSavesIllustrations(t *testing.T) {
	figma := newFakeFigma(t)
	dir := designsApp(t, "figd_secret")
	rocket := layer("2:1", "GROUP", "Rocket / big", 110, 60, 300, 200, `,"absoluteRenderBounds":{"x":105,"y":55,"width":310,"height":210}`, layer("3:1", "VECTOR", "flame", 110, 60, 90, 90, ""))
	hero := layer("2:2", "FRAME", "Hero", 100, 300, 390, 200, photoFill, layer("9:9", "TEXT", "t", 0, 0, 50, 20, someText))
	figma.layers = map[string]string{
		"1:2": layer("1:2", "FRAME", "Home", 100, 50, 390, 844, "", rocket, hero),
		"1:3": layer("1:3", "FRAME", "Cart", 100, 50, 390, 844, "", rocket, layer("9:8", "TEXT", "t", 0, 0, 50, 20, someText)),
	}

	var result designImport
	designsCall(t, "POST", "candyapp/import", importBody("1:2", "1:3"), &result)
	if len(result.Imported) != 2 || len(result.Problems) != 0 || result.Illustrations != 3 || figma.leaked {
		t.Fatalf("import: %+v, token sent to the storage: %v", result, figma.leaked)
	}
	// Frames, their pictures, the cut-outs, the photos.
	if len(figma.requests) != 4 {
		t.Errorf("requests: %v", figma.requests)
	}
	folder := filepath.Join(dir, "design", result.File)
	assets := func() []string {
		entries, _ := os.ReadDir(filepath.Join(folder, "assets"))
		names := []string{}
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		return names
	}
	first := assets()
	if len(first) != 2 || !strings.HasPrefix(first[0], "hero-") || !strings.HasSuffix(first[0], ".jpg") || !strings.HasPrefix(first[1], "rocket-big-") || !strings.HasSuffix(first[1], ".png") {
		t.Fatalf("assets: %v", first)
	}
	at := "design/" + result.File + "/assets/"
	home, _ := os.ReadFile(filepath.Join(folder, "home.md"))
	for _, want := range []string{
		"- " + at + first[1] + `: illustration "Rocket / big", 310x210 at 5,5`,
		"- " + at + first[0] + `: background (cover) of "Hero", 390x200 at 0,250`,
		"illustration=" + at + first[1], "background-image=" + at + first[0], `text="words"`,
	} {
		if !strings.Contains(string(home), want) {
			t.Errorf("description lacks %s:\n%s", want, home)
		}
	}
	if strings.Contains(string(home), "flame") {
		t.Error("the parts of an illustration are described")
	}

	// Refused on refresh: the earlier files stay, and so does the list.
	figma.refuse = func(url string) int {
		if strings.Contains(url, "2%3A1") || strings.HasSuffix(url, "/images") {
			return http.StatusTooManyRequests
		}
		return 0
	}
	figma.requests = nil
	designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result)
	again, _ := os.ReadFile(filepath.Join(folder, "home.md"))
	if len(result.Problems) != 0 || fmt.Sprint(assets()) != fmt.Sprint(first) || string(again) != string(home) || len(figma.requests) != 3 {
		t.Errorf("refresh: %+v, %v, %v", result, assets(), figma.requests)
	}

	// Without an earlier file it is a problem, and the layers are described.
	os.RemoveAll(filepath.Join(folder, "assets"))
	designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result)
	home, _ = os.ReadFile(filepath.Join(folder, "home.md"))
	if len(result.Imported) != 2 || len(result.Problems) != 2 || !strings.HasPrefix(result.Problems[0], "Home: 2 illustrations (Figma's request limit") || !strings.Contains(string(home), "flame") {
		t.Errorf("refused: %+v\n%s", result, home)
	}

	// The hero leaves the design; the rocket stays until no frame has it.
	figma.refuse = nil
	designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result)
	figma.layers["1:2"] = layer("1:2", "FRAME", "Home", 100, 50, 390, 844, "", rocket, layer("9:8", "TEXT", "t", 0, 0, 50, 20, someText))
	designsCall(t, "POST", "candyapp/"+result.File+"/refresh", "", &result)
	if fmt.Sprint(assets()) != "["+first[1]+"]" {
		t.Errorf("after a change in Figma: %v", assets())
	}
	designsCall(t, "DELETE", "candyapp/"+result.File+"/home", "", nil)
	if len(assets()) != 1 {
		t.Error("deleted an illustration still in use")
	}
	designsCall(t, "DELETE", "candyapp/"+result.File+"/cart", "", nil)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("left: %v", assets())
	}
}

// design.json comes from the repository: it must not name files to delete.
func TestDesignAssetsAreChecked(t *testing.T) {
	got := safeDesignAssets([]designAsset{
		{"a-0123abcd.png", "1:2"}, {"../a-0123abcd.png", "1:2"}, {"a-0123abcd.svg", "1:2"}, {"notes.txt", "1:2"}, {"b-0123abcd.jpg", "x"},
	})
	if len(got) != 1 || got[0].File != "a-0123abcd.png" {
		t.Errorf("%v", got)
	}
	if figmaImageType([]byte("<svg onload=x>")) != "" || figmaImageType([]byte("RIFF1234WEBPVP8 ")) != "webp" {
		t.Error("image types")
	}
}
