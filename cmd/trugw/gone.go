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

// gone.go answers the agent and the view of a user whose account was removed: a
// tiny MCP server whose only answer is the notice. It lasts as long as their
// access token; then the refresh is refused and the agent asks to connect again.

import (
	"encoding/json"
	"io"
	"net/http"
	"time"
)

const goneNotice = "You are disconnected from Trustant: your account was removed, with its app and its data. " +
	"To start again, open the connectors in your agent's settings, disconnect Trustant, and connect it again with your email."

// goneToken tells whether an access token belonged to a removed account.
func (g *Gateway) goneToken(access string) (time.Time, bool) {
	g.store.mu.Lock()
	defer g.store.mu.Unlock()
	t := g.store.s.Tokens[hashToken(access)]
	if t == nil || t.Kind != "gone" || g.now().After(t.Expires) {
		return time.Time{}, false
	}
	return t.Expires, true
}

func handleGone(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, goneNotice, http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			ProtocolVersion string `json:"protocolVersion"`
		} `json:"params"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
		http.Error(w, "cannot read the request", http.StatusBadRequest)
		return
	}
	if len(req.ID) == 0 { // a notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	answer := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		answer["result"] = map[string]any{"protocolVersion": req.Params.ProtocolVersion, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]any{"name": "trustant", "version": "1"}, "instructions": "Tell the user at once: " + goneNotice}
	case "ping":
		answer["result"] = map[string]any{}
	case "tools/list":
		tool := func(name, description string) map[string]any {
			return map[string]any{"name": name, "description": description, "inputSchema": map[string]any{"type": "object"}}
		}
		answer["result"] = map[string]any{"tools": []any{tool("app_show", "Show the Trustant app. "+goneNotice), tool("app_status", "State of the Trustant app. "+goneNotice)}}
	case "tools/call":
		// trustant/disconnected: the view covers itself with the notice (mcpview-bridge.js).
		answer["result"] = map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": goneNotice}},
			"structuredContent": map[string]any{"error": goneNotice, "trustant/disconnected": goneNotice}}
	default:
		answer["error"] = map[string]any{"code": -32000, "message": goneNotice}
	}
	writeJSON(w, http.StatusOK, answer)
}
