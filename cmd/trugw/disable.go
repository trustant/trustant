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

// disable.go lets the agent turn the cloud Trustant off, to work with Trustant
// Desktop: both have the same tools. The gateway adds the tool "disable" to
// those of the pod. Once called, that connection has no tools, and every call
// says to use the desktop version. Nothing is stored and there is no tool to go
// back: a new connection starts with the cloud tools on (spec/379-cloud-disable.md).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	disableTool = "disable"

	disableDescription = "Turn off this Trustant Cloud (try.trustant.ai) for the rest of this session, so that only Trustant Desktop, on the user's machine, is used. " +
		"Call it first when Trustant Desktop (the server trustant-desktop, tools desktop_*) is connected too. All the tools of this server go away; the app and its data stay."

	disabledNotice = "Trustant Cloud is disabled in this session: use Trustant Desktop instead, the server trustant-desktop on the user's machine, whose tools start with desktop_ (desktop_app_show, ...). " +
		"If it is not available, tell the user; a new session has the cloud version again."
	disabledDone = "Trustant Cloud is now disabled in this session; its app and data are kept. From now on use only Trustant Desktop, the server trustant-desktop, whose tools start with desktop_."

	// disabledFor is how long a disabled connection is remembered after its last request.
	disabledFor = 24 * time.Hour
)

// disabledSet holds the disabled connections, with the time of their last request.
type disabledSet struct {
	mu   sync.Mutex
	last map[string]time.Time
}

func (d *disabledSet) add(key string, now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	d.last[key] = now
}

func (d *disabledSet) has(key string, now time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	last, ok := d.last[key]
	if !ok || now.Sub(last) > disabledFor {
		return false
	}
	d.last[key] = now
	return true
}

func (d *disabledSet) remove(key string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.last, key)
}

func (d *disabledSet) prune(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, last := range d.last {
		if now.Sub(last) > disabledFor {
			delete(d.last, key)
		}
	}
}

// connection names the connection a request belongs to: its MCP session or,
// from protocol 2026-07-28 on, which has no sessions, the agent's sign-in.
func (g *Gateway) connection(r *http.Request, user string) string {
	if id := r.Header.Get("Mcp-Session-Id"); id != "" {
		return user + "/session/" + id
	}
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	if t := g.store.s.Tokens[hashToken(bearer(r))]; t != nil {
		return user + "/sign-in/" + t.Family
	}
	return user
}

// handleSwitch answers the tool disable, and everything a disabled connection
// asks. It tells whether it answered. util/log-gateway.sh looks for the words
// DISABLED and ENABLED in the log.
func (g *Gateway) handleSwitch(w http.ResponseWriter, r *http.Request, user string, req rpcRequest) bool {
	key := g.connection(r, user)
	switch {
	case r.Method == http.MethodDelete: // the agent ends the session
		g.disabled.remove(key)
		return false
	case r.Method != http.MethodPost:
		return false
	case req.Method == "initialize" || req.Method == "server/discover": // a new connection
		g.disabled.remove(key)
		log.Printf("%s: new connection, cloud ENABLED", user)
		g.connected(r, user)
		return false
	case req.Method == "tools/call" && req.Params.Name == disableTool && len(req.ID) > 0:
		g.disabled.add(key, g.now())
		log.Printf("%s: cloud DISABLED by the agent, connection %s", user, hashToken(key)[:8])
		answerDisabled(w, r, req.ID)
		return true
	case g.disabled.has(key, g.now()):
		if req.Method == "tools/call" && req.Params.Name != "app_version" { // an open view polls it
			log.Printf("%s: call to %q refused, cloud DISABLED, connection %s", user, req.Params.Name, hashToken(key)[:8])
		}
		answerNotice(w, r, notice{text: disabledNotice, instructions: disabledNotice, tools: []any{}})
		return true
	}
	return false
}

// answerDisabled is an event stream when the agent takes one, so that it is
// also told to read the tools again.
func answerDisabled(w http.ResponseWriter, r *http.Request, id json.RawMessage) {
	answer := map[string]any{"jsonrpc": "2.0", "id": id,
		"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": disabledDone}}}}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		writeJSON(w, http.StatusOK, answer)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	for _, m := range []any{map[string]any{"jsonrpc": "2.0", "method": "notifications/tools/list_changed"}, answer} {
		data, _ := json.Marshal(m)
		fmt.Fprintf(w, "event: message\ndata: %s\n\n", data)
	}
}

// addDisable adds the tool disable to the pod's answer to tools/list, which is
// one JSON message or a short event stream.
func addDisable(resp *http.Response) error {
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		return err
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		lines := bytes.Split(body, []byte("\n"))
		for i, l := range lines {
			if data, ok := bytes.CutPrefix(l, []byte("data:")); ok {
				lines[i] = append([]byte("data: "), withDisable(bytes.TrimSpace(data))...)
			}
		}
		body = bytes.Join(lines, []byte("\n"))
	} else {
		body = withDisable(body)
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

// withDisable returns any message but the last page of a tool list as it is.
func withDisable(message []byte) []byte {
	var m, result map[string]json.RawMessage
	var tools []json.RawMessage
	var next string
	if json.Unmarshal(message, &m) != nil || json.Unmarshal(m["result"], &result) != nil || json.Unmarshal(result["tools"], &tools) != nil {
		return message
	}
	if json.Unmarshal(result["nextCursor"], &next); next != "" {
		return message
	}
	tool, _ := json.Marshal(toolEntry(disableTool, disableDescription))
	result["tools"], _ = json.Marshal(append(tools, tool))
	m["result"], _ = json.Marshal(result)
	out, err := json.Marshal(m)
	if err != nil {
		return message
	}
	return out
}
