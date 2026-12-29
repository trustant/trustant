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
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Reading Figma files through its REST API (spec/355-figma-import.md). The API
// can only read: it cannot create or change a design. The token goes to
// api.figma.com and nowhere else.

const (
	figmaTimeout        = 90 * time.Second
	figmaMaxJSON        = 60 << 20
	figmaMaxPicture     = 5 << 20
	figmaMaxFrames      = 20
	figmaMaxDescription = 40000 // characters; Pi reads at most 50 KB in one call
)

// Replaced by the tests.
var (
	figmaAPI  = "https://api.figma.com"
	figmaHTTP = &http.Client{
		Timeout: figmaTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not followed")
		},
	}
)

var (
	figmaKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9]{10,64}$`)
	figmaPathPattern = regexp.MustCompile(`^/(?:design|file|proto)/([A-Za-z0-9]{10,64})(?:/branch/([A-Za-z0-9]{10,64}))?(?:/|$)`)
	figmaNodePattern = regexp.MustCompile(`^I?\d+:\d+(?:;\d+:\d+)*$`)
	pngSignature     = []byte("\x89PNG\r\n\x1a\n")
)

// figmaError is a failure to show to the user as it is.
type figmaError struct {
	status  int
	message string
}

func (e *figmaError) Error() string { return e.message }

func figmaBadRequest(format string, args ...any) error {
	return &figmaError{http.StatusBadRequest, fmt.Sprintf(format, args...)}
}

func figmaUpstream(format string, args ...any) error {
	return &figmaError{http.StatusBadGateway, fmt.Sprintf(format, args...)}
}

// parseFigmaLink accepts a link to a Figma file and nothing else, since the key
// goes into a URL. Links write 1-2 for the node 1:2.
func parseFigmaLink(link string) (key, node string, err error) {
	bad := figmaBadRequest("Paste a Figma link, like https://www.figma.com/design/<file>/<name>?node-id=1-2")
	u, parseErr := url.Parse(strings.TrimSpace(link))
	if parseErr != nil || u.Scheme != "https" || (u.Host != "www.figma.com" && u.Host != "figma.com") {
		return "", "", bad
	}
	match := figmaPathPattern.FindStringSubmatch(u.Path)
	if match == nil {
		return "", "", bad
	}
	key = match[1]
	if match[2] != "" {
		key = match[2]
	}
	// Go drops a value with a bare ";", which the ids of instances contain.
	u.RawQuery = strings.ReplaceAll(u.RawQuery, ";", "%3B")
	if raw := u.Query().Get("node-id"); raw != "" {
		node = strings.ReplaceAll(raw, "-", ":")
		if !figmaNodePattern.MatchString(node) {
			return "", "", figmaBadRequest("The Figma link has an invalid node-id")
		}
	}
	return key, node, nil
}

// handleFigmaToken handles /api/figma/token: POST saves the token, DELETE
// removes it. The answer says only whether there is one.
func handleFigmaToken(w http.ResponseWriter, r *http.Request) {
	token := ""
	switch r.Method {
	case http.MethodPost:
		var req struct {
			Token string `json:"token"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "Invalid request")
			return
		}
		var err error
		if token, err = validateSecretToken("Figma token", req.Token); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if token == "" {
			writeJSONError(w, http.StatusBadRequest, "Paste a token first")
			return
		}
	case http.MethodDelete:
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "Method not allowed")
		return
	}
	if err := updateSecretToken("Figma token", figmaTokenPath(), token, token == ""); err != nil {
		log.Printf("figma: %v", err)
		writeJSONError(w, http.StatusInternalServerError, "The token file could not be written")
		return
	}
	writeJSON(w, map[string]any{"has_token": hasFigmaToken()})
}

type figmaColor struct{ R, G, B, A float64 }

type figmaPaint struct {
	Type          string
	Visible       *bool
	Opacity       *float64
	Color         *figmaColor
	ImageRef      string
	ScaleMode     string
	GradientStops []struct{ Color figmaColor }
}

type figmaBox struct{ X, Y, Width, Height float64 }

type figmaNode struct {
	ID, Name, Type        string
	Visible               *bool
	AbsoluteBoundingBox   *figmaBox
	AbsoluteRenderBounds  *figmaBox // with shadows and strokes: what a picture of it shows
	IsMask                bool
	ExportSettings        []struct{ Format string }
	LayoutMode            string
	LayoutWrap            string
	ItemSpacing           float64
	PaddingTop            float64
	PaddingRight          float64
	PaddingBottom         float64
	PaddingLeft           float64
	PrimaryAxisAlignItems string
	CounterAxisAlignItems string
	Fills, Strokes        []figmaPaint
	StrokeWeight          float64
	CornerRadius          float64
	Opacity               *float64
	Effects               []struct {
		Type    string
		Visible *bool
		Radius  float64
		Color   *figmaColor
		Offset  *struct{ X, Y float64 }
	}
	Characters string
	Style      struct {
		FontFamily          string
		FontSize            float64
		FontWeight          float64
		LineHeightPx        float64
		LetterSpacing       float64
		TextAlignHorizontal string
	}
	TransitionNodeID string
	Interactions     []struct {
		Actions []struct{ DestinationID string }
	}
	Children []*figmaNode
}

func figmaVisible(v *bool) bool { return v == nil || *v }

// figmaGet reads one answer of the API into target.
func figmaGet(ctx context.Context, token, path string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, figmaAPI+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Figma-Token", token)
	resp, err := figmaHTTP.Do(req)
	if err != nil {
		log.Printf("figma: %v", err)
		return figmaUpstream("Figma did not answer. Try again.")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return figmaUpstream("Figma refused the token. Check in Configure that it is still valid and can read file content, and that you can open the file.")
	case http.StatusNotFound:
		return figmaUpstream("Figma has no such file, or your account cannot open it.")
	case http.StatusTooManyRequests:
		wait := "Try again later."
		if seconds, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && seconds > 0 {
			wait = "Try again in " + (time.Duration(seconds) * time.Second).String() + "."
		}
		return &figmaError{http.StatusTooManyRequests, "Figma's request limit is reached. " + wait}
	default:
		return figmaUpstream("Figma answered HTTP %d.", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, figmaMaxJSON+1))
	if err != nil {
		return figmaUpstream("Figma's answer was interrupted. Try again.")
	}
	if len(body) > figmaMaxJSON {
		return figmaBadRequest("This Figma file is too large. Import fewer or smaller frames.")
	}
	if err := json.Unmarshal(body, target); err != nil {
		log.Printf("figma: %v", err)
		return figmaUpstream("Figma sent an answer that could not be read.")
	}
	return nil
}

type figmaFrame struct {
	NodeID string `json:"nodeId"`
	Name   string `json:"name"`
	Page   string `json:"page,omitempty"`
}

type figmaNodes struct {
	Name  string
	Nodes map[string]*struct{ Document *figmaNode }
}

// listFigmaFrames returns the frames a link leads to: the one it names, or
// those of its page or file.
func listFigmaFrames(ctx context.Context, token, link string) (name string, frames []figmaFrame, err error) {
	key, node, err := parseFigmaLink(link)
	if err != nil {
		return "", nil, err
	}
	frames = []figmaFrame{}
	add := func(page *figmaNode) {
		for _, child := range page.Children {
			switch child.Type {
			case "FRAME", "COMPONENT", "COMPONENT_SET", "SECTION", "INSTANCE":
				if figmaVisible(child.Visible) {
					frames = append(frames, figmaFrame{child.ID, child.Name, page.Name})
				}
			}
		}
	}
	if node == "" {
		var file struct {
			Name     string
			Document figmaNode
		}
		if err := figmaGet(ctx, token, "/v1/files/"+key+"?depth=2", &file); err != nil {
			return "", nil, err
		}
		for _, page := range file.Document.Children {
			add(page)
		}
		return file.Name, frames, nil
	}
	var answer figmaNodes
	if err := figmaGet(ctx, token, "/v1/files/"+key+"/nodes?depth=1&ids="+url.QueryEscape(node), &answer); err != nil {
		return "", nil, err
	}
	found := answer.Nodes[node]
	if found == nil || found.Document == nil {
		return "", nil, figmaBadRequest("The Figma file has no layer with that node-id.")
	}
	// A link copied with nothing selected points to the page.
	if found.Document.Type == "CANVAS" {
		add(found.Document)
	} else {
		frames = append(frames, figmaFrame{NodeID: node, Name: found.Document.Name})
	}
	return answer.Name, frames, nil
}

type figmaDesign struct {
	node       *figmaNode
	picture    []byte
	problem    string
	art        []*figmaArt
	artLeftOut int
}

// figmaLimited says that Figma refuses more requests for now.
func figmaLimited(err error) bool {
	var failure *figmaError
	return errors.As(err, &failure) && failure.status == http.StatusTooManyRequests
}

// figmaProblem is an error as the problem of a frame, in a list of them.
func figmaProblem(err error) string { return strings.TrimSuffix(err.Error(), ".") }

// fetchFigmaDesigns reads frames and their pictures, with as few requests as
// possible: Figma limits them. A frame that fails has a problem instead of a
// picture; an error means that no picture could be read.
func fetchFigmaDesigns(ctx context.Context, token, key string, ids []string) (string, map[string]*figmaDesign, error) {
	var answer figmaNodes
	list := url.QueryEscape(strings.Join(ids, ","))
	if err := figmaGet(ctx, token, "/v1/files/"+key+"/nodes?ids="+list, &answer); err != nil {
		return "", nil, err
	}
	designs := map[string]*figmaDesign{}
	var wanted []string
	for _, id := range ids {
		design := &figmaDesign{}
		designs[id] = design
		if found := answer.Nodes[id]; found == nil || found.Document == nil {
			design.problem = "it is no longer in the Figma file"
		} else {
			design.node = found.Document
			wanted = append(wanted, id)
		}
	}
	// Twice the size is sharp on any screen; a picture too large for that, or
	// that Figma cannot make in time, is asked again at its own size.
	for _, scale := range []string{"2", "1"} {
		if len(wanted) == 0 {
			break
		}
		var pictures struct{ Images map[string]*string }
		err := figmaGet(ctx, token, "/v1/images/"+key+"?format=png&scale="+scale+"&ids="+url.QueryEscape(strings.Join(wanted, ",")), &pictures)
		if err != nil {
			if scale == "2" && !figmaLimited(err) {
				continue
			}
			if !figmaAnyPicture(designs) {
				return "", nil, err
			}
			// The pictures already read at twice the size are kept.
			for _, id := range wanted {
				designs[id].problem = figmaProblem(err)
			}
			break
		}
		var wait sync.WaitGroup
		slots := make(chan struct{}, 4)
		for _, id := range wanted {
			address := pictures.Images[id]
			design := designs[id]
			if address == nil {
				design.problem = "Figma could not make its picture"
				continue
			}
			wait.Add(1)
			go func() {
				defer wait.Done()
				slots <- struct{}{}
				defer func() { <-slots }()
				design.picture, design.problem = figmaPicture(ctx, *address)
			}()
		}
		wait.Wait()
		again := wanted[:0:0]
		for _, id := range wanted {
			if designs[id].picture == nil {
				again = append(again, id)
			}
		}
		wanted = again
	}
	return answer.Name, designs, nil
}

func figmaAnyPicture(designs map[string]*figmaDesign) bool {
	for _, design := range designs {
		if design.picture != nil {
			return true
		}
	}
	return false
}

// figmaPicture downloads a picture from the storage host Figma names. The token
// must not go there.
func figmaPicture(ctx context.Context, address string) ([]byte, string) {
	data, problem := figmaDownload(ctx, address)
	if problem == "" && !bytes.HasPrefix(data, pngSignature) {
		return nil, "its picture could not be downloaded"
	}
	return data, problem
}

const figmaTooLarge = "its picture is larger than 5 MB"

func figmaDownload(ctx context.Context, address string) ([]byte, string) {
	const failed = "its picture could not be downloaded"
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "https" {
		return nil, failed
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, failed
	}
	resp, err := figmaHTTP.Do(req)
	if err != nil {
		return nil, failed
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, figmaMaxPicture+1))
	if err != nil || resp.StatusCode != http.StatusOK {
		return nil, failed
	}
	if len(data) > figmaMaxPicture {
		return nil, figmaTooLarge
	}
	return data, ""
}

func figmaHex(c *figmaColor, opacity *float64) string {
	if c == nil {
		return ""
	}
	part := func(v float64) int { return int(math.Round(math.Min(1, math.Max(0, v)) * 255)) }
	alpha := c.A
	if opacity != nil {
		alpha *= *opacity
	}
	text := fmt.Sprintf("#%02x%02x%02x", part(c.R), part(c.G), part(c.B))
	if alpha < 0.995 {
		text += fmt.Sprintf("%02x", part(alpha))
	}
	return text
}

func figmaPaints(paints []figmaPaint) string {
	var parts []string
	for _, p := range paints {
		switch {
		case !figmaVisible(p.Visible):
		case p.Type == "SOLID":
			parts = append(parts, figmaHex(p.Color, p.Opacity))
		case p.Type == "IMAGE":
			parts = append(parts, "image")
		default:
			var stops []string
			for _, stop := range p.GradientStops {
				stops = append(stops, figmaHex(&stop.Color, p.Opacity))
			}
			parts = append(parts, "gradient("+strings.Join(stops, ",")+")")
		}
	}
	return strings.Join(parts, "+")
}

func figmaNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

func firstRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// describeFigma writes one line per visible layer: what is needed to rebuild
// it, nothing else. names gives the imported frames that links lead to, art the
// illustrations saved as files, by layer.
func describeFigma(root *figmaNode, names map[string]string, art map[string]savedArt, limit int) string {
	var out strings.Builder
	origin := figmaBox{}
	if root.AbsoluteBoundingBox != nil {
		origin = *root.AbsoluteBoundingBox
	}
	size, cut := 0, false
	var visit func(node *figmaNode, depth int)
	visit = func(node *figmaNode, depth int) {
		if cut || !figmaVisible(node.Visible) {
			return
		}
		parts := []string{node.Type, strconv.Quote(firstRunes(node.Name, 80))}
		add := func(key, value string) {
			if value != "" && value != "0" {
				parts = append(parts, key+"="+value)
			}
		}
		if box := node.AbsoluteBoundingBox; box != nil {
			parts = append(parts, fmt.Sprintf("%.0fx%.0f at %.0f,%.0f", box.Width, box.Height, box.X-origin.X, box.Y-origin.Y))
		}
		if node.LayoutMode == "HORIZONTAL" || node.LayoutMode == "VERTICAL" {
			direction := "column"
			if node.LayoutMode == "HORIZONTAL" {
				direction = "row"
			}
			add("layout", direction)
			if node.LayoutWrap == "WRAP" {
				add("wrap", "yes")
			}
			add("gap", figmaNumber(node.ItemSpacing))
			if node.PaddingTop != 0 || node.PaddingRight != 0 || node.PaddingBottom != 0 || node.PaddingLeft != 0 {
				add("padding", strings.Join([]string{figmaNumber(node.PaddingTop), figmaNumber(node.PaddingRight), figmaNumber(node.PaddingBottom), figmaNumber(node.PaddingLeft)}, ","))
			}
			add("justify", node.PrimaryAxisAlignItems)
			add("align", node.CounterAxisAlignItems)
		}
		if node.Type == "TEXT" {
			add("color", figmaPaints(node.Fills))
		} else {
			add("fill", figmaPaints(node.Fills))
		}
		if stroke := figmaPaints(node.Strokes); stroke != "" {
			add("stroke", stroke+" "+figmaNumber(node.StrokeWeight)+"px")
		}
		add("radius", figmaNumber(node.CornerRadius))
		if node.Opacity != nil && *node.Opacity < 1 {
			parts = append(parts, fmt.Sprintf("opacity=%.2f", *node.Opacity))
		}
		for _, effect := range node.Effects {
			if !figmaVisible(effect.Visible) {
				continue
			}
			text := strings.ToLower(effect.Type) + "("
			if effect.Offset != nil {
				text += figmaNumber(effect.Offset.X) + "," + figmaNumber(effect.Offset.Y) + ","
			}
			text += figmaNumber(effect.Radius)
			if effect.Color != nil {
				text += "," + figmaHex(effect.Color, nil)
			}
			add("effect", text+")")
		}
		if node.Type == "TEXT" {
			parts = append(parts, fmt.Sprintf("font=%q %spx/%spx %s", node.Style.FontFamily, figmaNumber(node.Style.FontSize), figmaNumber(node.Style.LineHeightPx), figmaNumber(node.Style.FontWeight)))
			add("spacing", figmaNumber(node.Style.LetterSpacing))
			if node.Style.TextAlignHorizontal != "LEFT" {
				add("text-align", strings.ToLower(node.Style.TextAlignHorizontal))
			}
			parts = append(parts, "text="+strconv.Quote(firstRunes(node.Characters, 2000)))
		}
		target := node.TransitionNodeID
		for _, interaction := range node.Interactions {
			for _, action := range interaction.Actions {
				if target == "" {
					target = action.DestinationID
				}
			}
		}
		if target != "" {
			if name, ok := names[target]; ok {
				add("click-opens", strconv.Quote(name))
			} else {
				add("click-opens", "another frame, not imported")
			}
		}
		saved, isSaved := art[node.ID]
		if isSaved && saved.background {
			add("background-image", saved.path)
		} else if isSaved {
			add("illustration", saved.path)
		}
		line := strings.Repeat("  ", min(depth, 30)) + strings.Join(parts, " ") + "\n"
		if size += len([]rune(line)); size > limit-200 {
			cut = true
			out.WriteString("[The rest of the design is left out: it is too long.]\n")
			return
		}
		out.WriteString(line)
		// The parts of a drawing say nothing that the picture does not, and
		// would invite to draw it again.
		if node.Type == "BOOLEAN_OPERATION" || isSaved && !saved.background {
			return
		}
		for _, child := range node.Children {
			visit(child, depth+1)
		}
	}
	visit(root, 0)
	return out.String()
}
