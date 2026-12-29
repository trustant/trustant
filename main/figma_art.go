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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// The illustrations of the imported designs, saved as files so that the
// application uses them as they are instead of drawing them again
// (spec/355-figma-import.md, section 7). They are found in the layers of the
// design, and Figma itself cuts them out, with a transparent background.

const (
	figmaMaxArt     = 30   // for each frame
	figmaMaxArtList = 6000 // characters of ids in one request: they go in its URL
)

var (
	figmaArtName       = regexp.MustCompile(`(?i)(?:^|[^a-z])(?:illustration|illustrazione|artwork|logo|logotype)$`)
	designAssetPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,60}-[0-9a-f]{8}\.(?:png|jpg|gif|webp)$`)
)

// figmaArt is an illustration found in a frame.
type figmaArt struct {
	node    *figmaNode
	fill    *figmaPaint // set for a photo behind other content: only the photo is taken
	data    []byte
	problem string
}

// designAsset is a saved illustration, in design.json.
type designAsset struct {
	File   string `json:"file"`
	NodeID string `json:"nodeId"`
}

type savedArt struct {
	path       string
	background bool
}

// box is what the file shows: a cut-out includes shadows and strokes.
func (a *figmaArt) box() figmaBox {
	if a.fill == nil && a.node.AbsoluteRenderBounds != nil {
		return *a.node.AbsoluteRenderBounds
	}
	return *a.node.AbsoluteBoundingBox
}

func figmaImageFill(node *figmaNode) *figmaPaint {
	for i := len(node.Fills) - 1; i >= 0; i-- { // the last one is on top
		if fill := &node.Fills[i]; fill.Type == "IMAGE" && figmaVisible(fill.Visible) {
			return fill
		}
	}
	return nil
}

type figmaContent struct{ text, photo, drawing bool }

// findFigmaArt returns the illustrations of a frame, in the order of its layers,
// and how many were left out because they are too many.
func findFigmaArt(root *figmaNode) (found []*figmaArt, leftOut int) {
	contents := map[*figmaNode]figmaContent{}
	var read func(node *figmaNode) figmaContent
	read = func(node *figmaNode) figmaContent {
		var c figmaContent
		if !figmaVisible(node.Visible) {
			return c
		}
		switch node.Type {
		case "TEXT":
			c.text = strings.TrimSpace(node.Characters) != ""
		case "VECTOR", "BOOLEAN_OPERATION", "STAR", "REGULAR_POLYGON":
			c.drawing = true
		}
		if node.Type != "TEXT" && !node.IsMask && figmaImageFill(node) != nil {
			c.photo = true
		}
		for _, child := range node.Children {
			inside := read(child)
			c.text = c.text || inside.text
			c.photo = c.photo || inside.photo
			c.drawing = c.drawing || inside.drawing
		}
		contents[node] = c
		return c
	}
	read(root)

	largeEnough := func(node *figmaNode, longest float64) bool {
		box := node.AbsoluteBoundingBox
		return box != nil && math.Min(box.Width, box.Height) >= 16 && math.Max(box.Width, box.Height) >= longest
	}
	// isArt says that the whole layer is one illustration.
	isArt := func(node *figmaNode) bool {
		c := contents[node]
		if node.Type == "SECTION" || node.Type == "COMPONENT_SET" {
			return false
		}
		if node != root && (c.photo || c.drawing) && figmaArtName.MatchString(strings.TrimSpace(node.Name)) {
			return largeEnough(node, 24)
		}
		exported := node != root && len(node.ExportSettings) > 0
		if c.text || !c.photo && !c.drawing && !exported {
			return false
		}
		longest := 64.0 // smaller drawings are icons
		if c.photo {
			longest = 32
		}
		if !largeEnough(node, longest) {
			return false
		}
		// An auto layout places separate things, and so do photos side by side.
		visible, photos := 0, []*figmaBox{}
		for _, child := range node.Children {
			if !figmaVisible(child.Visible) {
				continue
			}
			visible++
			if contents[child].photo && child.AbsoluteBoundingBox != nil {
				photos = append(photos, child.AbsoluteBoundingBox)
			}
		}
		if visible > 1 && (node.LayoutMode == "HORIZONTAL" || node.LayoutMode == "VERTICAL" || node.LayoutMode == "GRID") {
			return false
		}
		return len(photos) < 2 || figmaOverlap(photos)
	}
	var visit func(node *figmaNode)
	visit = func(node *figmaNode) {
		if !figmaVisible(node.Visible) || node.IsMask || node.Type == "TEXT" || !figmaNodePattern.MatchString(node.ID) {
			return
		}
		if isArt(node) {
			found = append(found, &figmaArt{node: node})
			return
		}
		if fill := figmaImageFill(node); fill != nil && len(node.Children) > 0 && largeEnough(node, 32) {
			found = append(found, &figmaArt{node: node, fill: fill})
		}
		for _, child := range node.Children {
			visit(child)
		}
	}
	visit(root)

	if leftOut = len(found) - figmaMaxArt; leftOut <= 0 {
		return found, 0
	}
	area := func(a *figmaArt) float64 { return a.node.AbsoluteBoundingBox.Width * a.node.AbsoluteBoundingBox.Height }
	largest := append([]*figmaArt{}, found...)
	sort.SliceStable(largest, func(i, j int) bool { return area(largest[i]) > area(largest[j]) })
	keep := map[*figmaArt]bool{}
	for _, art := range largest[:figmaMaxArt] {
		keep[art] = true
	}
	kept := found[:0:0]
	for _, art := range found {
		if keep[art] {
			kept = append(kept, art)
		}
	}
	return kept, leftOut
}

func figmaOverlap(boxes []*figmaBox) bool {
	for i, a := range boxes {
		for _, b := range boxes[i+1:] {
			if a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height {
				return true
			}
		}
	}
	return false
}

// readFigmaArt finds and downloads the illustrations of the designs that have a
// picture. One that cannot be read has a problem; the designs are good anyway.
// failed is the last failure of the import: after a request limit nothing more
// is asked.
func readFigmaArt(ctx context.Context, token, key string, designs map[string]*figmaDesign, failed error) {
	cutOuts, photos := map[string][]*figmaArt{}, map[string][]*figmaArt{}
	for _, design := range designs {
		if design.node == nil || design.picture == nil {
			continue
		}
		design.art, design.artLeftOut = findFigmaArt(design.node)
		for _, art := range design.art {
			if art.fill == nil {
				cutOuts[art.node.ID] = append(cutOuts[art.node.ID], art)
			} else {
				photos[art.fill.ImageRef] = append(photos[art.fill.ImageRef], art)
			}
		}
	}
	limited := failed
	// ask makes one request, unless Figma has already refused them.
	ask := func(path string, target any) error {
		if figmaLimited(limited) {
			return limited
		}
		err := figmaGet(ctx, token, path, target)
		if err != nil {
			limited = err
		}
		return err
	}

	wanted := make([]string, 0, len(cutOuts))
	for id := range cutOuts {
		wanted = append(wanted, id)
	}
	sort.Strings(wanted)
	for _, scale := range []string{"2", "1"} {
		var again []string
		for len(wanted) > 0 {
			count, length := 0, 0
			for count < len(wanted) && (count == 0 || length+len(wanted[count]) < figmaMaxArtList) {
				length += len(wanted[count]) + 1
				count++
			}
			batch := wanted[:count]
			wanted = wanted[count:]
			var pictures struct{ Images map[string]*string }
			if err := ask("/v1/images/"+key+"?format=png&scale="+scale+"&ids="+url.QueryEscape(strings.Join(batch, ",")), &pictures); err != nil {
				for _, id := range batch {
					setFigmaArt(cutOuts[id], nil, figmaProblem(err))
				}
				again = append(again, batch...)
				continue
			}
			downloadFigmaArt(ctx, cutOuts, batch, pictures.Images)
			for _, id := range batch {
				if cutOuts[id][0].problem == figmaTooLarge {
					again = append(again, id)
				}
			}
		}
		wanted = again
	}

	if len(photos) == 0 {
		return
	}
	var answer struct {
		Meta struct{ Images map[string]*string }
	}
	err := ask("/v1/files/"+key+"/images", &answer)
	refs := make([]string, 0, len(photos))
	for ref := range photos {
		refs = append(refs, ref)
		if err != nil {
			setFigmaArt(photos[ref], nil, figmaProblem(err))
		}
	}
	if err == nil {
		downloadFigmaArt(ctx, photos, refs, answer.Meta.Images)
	}
}

func setFigmaArt(arts []*figmaArt, data []byte, problem string) {
	for _, art := range arts {
		art.data, art.problem = data, problem
	}
}

func downloadFigmaArt(ctx context.Context, arts map[string][]*figmaArt, keys []string, addresses map[string]*string) {
	var wait sync.WaitGroup
	slots := make(chan struct{}, 4)
	for _, key := range keys {
		address, group := addresses[key], arts[key]
		if address == nil {
			setFigmaArt(group, nil, "Figma could not make its picture")
			continue
		}
		wait.Add(1)
		go func() {
			defer wait.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			data, problem := figmaDownload(ctx, *address)
			if problem == "" && figmaImageType(data) == "" {
				data, problem = nil, "its picture has an unknown format"
			}
			setFigmaArt(group, data, problem)
		}()
	}
	wait.Wait()
}

// figmaImageType is the extension of a picture that browsers show, from its
// content. SVG is not one of them: it can contain scripts.
func figmaImageType(data []byte) string {
	switch {
	case bytes.HasPrefix(data, pngSignature):
		return "png"
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "jpg"
	case bytes.HasPrefix(data, []byte("GIF8")):
		return "gif"
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		return "webp"
	}
	return ""
}

func safeDesignAssets(assets []designAsset) []designAsset {
	var safe []designAsset
	for _, asset := range assets {
		if designAssetPattern.MatchString(asset.File) && figmaNodePattern.MatchString(asset.NodeID) {
			safe = append(safe, asset)
		}
	}
	return safe
}

// saveFigmaArt writes the illustrations of a frame and lists them in it. One
// that could not be read keeps the file of an earlier import; missing says how
// many have none.
func saveFigmaArt(root *os.Root, file string, frame *designFrame, design *figmaDesign) (saved map[string]savedArt, missing string, err error) {
	folder := path.Join("design", file, "assets")
	earlier := map[string]string{}
	for _, asset := range frame.Assets {
		earlier[asset.NodeID] = asset.File
	}
	saved, frame.Assets = map[string]savedArt{}, nil
	if len(design.art) == 0 {
		return saved, "", nil
	}
	if err := root.Mkdir(folder, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, "", err
	}
	if info, err := root.Lstat(folder); err != nil || !info.IsDir() {
		return nil, "", errors.New(folder + " is not a folder")
	}
	count, problem := 0, ""
	for _, art := range design.art {
		name := earlier[art.node.ID]
		if art.data != nil {
			// The content is part of the name: a drawing used in many frames is
			// one file, and a changed one never shows an old copy.
			sum := sha256.Sum256(art.data)
			name = designSlug(art.node.Name, "illustration", 40) + "-" + hex.EncodeToString(sum[:4]) + "." + figmaImageType(art.data)
			if err := writeDesignFile(root, path.Join(folder, name), art.data); err != nil {
				return nil, "", err
			}
		} else if info, err := root.Lstat(path.Join(folder, name)); name == "" || err != nil || !info.Mode().IsRegular() {
			count, problem = count+1, art.problem
			continue
		}
		frame.Assets = append(frame.Assets, designAsset{File: name, NodeID: art.node.ID})
		saved[art.node.ID] = savedArt{path.Join(folder, name), art.fill != nil}
	}
	switch count {
	case 0:
	case 1:
		missing = "one illustration (" + problem + ")"
	default:
		missing = fmt.Sprintf("%d illustrations (%s)", count, problem)
	}
	return saved, missing, nil
}

// listFigmaArt is the start of a description: the files to use as they are.
func listFigmaArt(design *figmaDesign, saved map[string]savedArt) string {
	if len(saved) == 0 {
		return ""
	}
	var out strings.Builder
	out.WriteString("Illustrations, cut out of the design and ready to use. Copy these files into the application and show them unchanged, in their place; do not draw them again:\n\n")
	origin := figmaBox{}
	if design.node.AbsoluteBoundingBox != nil {
		origin = *design.node.AbsoluteBoundingBox
	}
	for _, art := range design.art {
		file, ok := saved[art.node.ID]
		if !ok {
			continue
		}
		box, kind := art.box(), "illustration"
		if art.fill != nil {
			kind = map[string]string{"FIT": "background (contain) of", "TILE": "background (repeated) of"}[art.fill.ScaleMode]
			if kind == "" {
				kind = "background (cover) of"
			}
		}
		fmt.Fprintf(&out, "- %s: %s %s, %.0fx%.0f at %.0f,%.0f\n", file.path, kind, strconv.Quote(firstRunes(art.node.Name, 80)),
			box.Width, box.Height, box.X-origin.X, box.Y-origin.Y)
	}
	if design.artLeftOut > 0 {
		fmt.Fprintf(&out, "\n%d smaller illustrations are only in the picture.\n", design.artLeftOut)
	}
	out.WriteString("\n")
	return out.String()
}

func designAssetFiles(design *designFile) map[string]bool {
	files := map[string]bool{}
	for _, frame := range design.Frames {
		for _, asset := range frame.Assets {
			files[asset.File] = true
		}
	}
	return files
}

// removeUnusedDesignAssets deletes the illustrations of before that no frame
// uses now. A file left behind does no harm, so failures are ignored.
func removeUnusedDesignAssets(root *os.Root, design *designFile, before map[string]bool) {
	folder := path.Join("design", design.ID, "assets")
	if info, err := root.Lstat(folder); err != nil || !info.IsDir() {
		return
	}
	used := designAssetFiles(design)
	for file := range before {
		if !used[file] {
			root.Remove(path.Join(folder, file))
		}
	}
	root.Remove(folder) // only when empty
}
