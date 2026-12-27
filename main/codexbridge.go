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
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// The Codex bridge (spec/366-restore-codex.md). Codex speaks only the Responses
// API; the AI chosen in Configure serves Chat Completions. This loopback server
// takes Codex's POST /v1/responses, calls <base URL>/chat/completions of the
// configured AI and streams the answer back as Responses events.

// codexBridgeAddr is loopback only: Codex runs next to the server, in the VM
// and in the pod.
const codexBridgeAddr = "127.0.0.1:8911"

// codexBridgeToken is what the bridge asks for, made at every server start and
// given to TruACP at launch: the real key of the AI never leaves the server,
// and another local process cannot use the bridge to spend it.
var codexBridgeToken = func() string {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}()

func codexBridgeBaseURL() string { return "http://" + codexBridgeAddr + "/v1" }

// codexBridgeClient has no overall timeout: an answer streams for minutes.
var codexBridgeClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	ResponseHeaderTimeout: 10 * time.Minute,
}}

// startCodexBridge listens in the background. The port may still belong to the
// server being replaced (air), so it tries for a while.
func startCodexBridge() {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/responses", handleCodexBridge)
	go func() {
		var ln net.Listener
		var err error
		for i := 0; i < 20; i++ {
			if ln, err = net.Listen("tcp", codexBridgeAddr); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil {
			log.Printf("codex bridge: cannot listen on %s, Codex will not reach the AI: %s", codexBridgeAddr, err)
			return
		}
		log.Printf("codex bridge: listening on %s", codexBridgeAddr)
		log.Printf("codex bridge: stopped: %s", http.Serve(ln, mux))
	}()
}

type codexJSON = map[string]interface{}

func codexStr(v interface{}) string {
	s, _ := v.(string)
	return s
}

// codexText flattens the content of a Responses item, or the output of a tool,
// to text: a string, or a list of parts with a `text`.
func codexText(v interface{}) string {
	switch value := v.(type) {
	case nil:
		return ""
	case string:
		return value
	case []interface{}:
		var parts []string
		for _, part := range value {
			if m, ok := part.(codexJSON); ok {
				if text, ok := m["text"].(string); ok {
					parts = append(parts, text)
				}
			}
		}
		return strings.Join(parts, "\n")
	case codexJSON:
		if content, ok := value["content"]; ok {
			return codexText(content)
		}
	}
	data, _ := json.Marshal(v)
	return string(data)
}

// codexChatContent converts the content parts of a message: text alone stays a
// string, which every server takes; with an image it is a list of parts.
func codexChatContent(v interface{}) interface{} {
	parts, ok := v.([]interface{})
	if !ok {
		return codexText(v)
	}
	var out []interface{}
	images := false
	for _, part := range parts {
		m, _ := part.(codexJSON)
		switch codexStr(m["type"]) {
		case "input_image":
			if url := codexStr(m["image_url"]); url != "" {
				images = true
				out = append(out, codexJSON{"type": "image_url", "image_url": codexJSON{"url": url}})
			}
		default:
			if text, ok := m["text"].(string); ok {
				out = append(out, codexJSON{"type": "text", "text": text})
			}
		}
	}
	if !images {
		return codexText(v)
	}
	return out
}

// codexTools is what the answer needs to know about the tools of a request.
type codexTools struct {
	// custom: the free-form tools, which the model calls as functions with one
	// argument, `input`.
	custom map[string]bool
	// namespaced: function name for the model -> namespace and name for Codex.
	// Codex groups tools (its own, and each MCP server) in namespaces, which
	// Chat Completions does not have.
	namespaced map[string][2]string
}

// codexNamespaced is the function name the model sees for a tool of a namespace.
func codexNamespaced(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "__" + name
}

// codexChatRequest translates a Responses request into a Chat Completions one.
func codexChatRequest(req codexJSON, maxOutput int) (chat codexJSON, known codexTools) {
	custom, namespaced := map[string]bool{}, map[string][2]string{}
	known = codexTools{custom: custom, namespaced: namespaced}
	var messages []interface{}
	system := []string{}
	if instructions := codexStr(req["instructions"]); instructions != "" {
		system = append(system, instructions)
	}
	started := false // a message that is not a system one was seen
	lastAssistant := func() codexJSON {
		if len(messages) > 0 {
			if last := messages[len(messages)-1].(codexJSON); last["role"] == "assistant" {
				return last
			}
		}
		message := codexJSON{"role": "assistant", "content": ""}
		messages = append(messages, message)
		return message
	}
	addCall := func(id, name, arguments string) {
		started = true
		message := lastAssistant()
		calls, _ := message["tool_calls"].([]interface{})
		message["tool_calls"] = append(calls, codexJSON{
			"id": id, "type": "function",
			"function": codexJSON{"name": name, "arguments": arguments},
		})
	}
	items, _ := req["input"].([]interface{})
	if text, ok := req["input"].(string); ok {
		items = []interface{}{codexJSON{"type": "message", "role": "user", "content": text}}
	}
	for _, raw := range items {
		item, _ := raw.(codexJSON)
		kind := codexStr(item["type"])
		if kind == "" && item["role"] != nil {
			kind = "message"
		}
		switch kind {
		case "message":
			role := codexStr(item["role"])
			if role == "developer" || role == "system" {
				// Many chat templates take one system message, the first: what
				// comes later is said as the user.
				if !started {
					system = append(system, codexText(item["content"]))
					continue
				}
				role = "user"
			}
			started = true
			messages = append(messages, codexJSON{"role": role, "content": codexChatContent(item["content"])})
		case "function_call":
			arguments := codexStr(item["arguments"])
			if arguments == "" {
				arguments = "{}"
			}
			addCall(codexStr(item["call_id"]), codexNamespaced(codexStr(item["namespace"]), codexStr(item["name"])), arguments)
		case "custom_tool_call":
			arguments, _ := json.Marshal(codexJSON{"input": codexStr(item["input"])})
			addCall(codexStr(item["call_id"]), codexStr(item["name"]), string(arguments))
		case "function_call_output", "custom_tool_call_output":
			started = true
			messages = append(messages, codexJSON{
				"role": "tool", "tool_call_id": codexStr(item["call_id"]), "content": codexText(item["output"]),
			})
		}
		// Reasoning items and the calls of tools the bridge does not offer are dropped.
	}
	if len(system) > 0 {
		messages = append([]interface{}{codexJSON{"role": "system", "content": strings.Join(system, "\n\n")}}, messages...)
	}

	var tools []interface{}
	var addTool func(tool codexJSON, namespace string)
	addTool = func(tool codexJSON, namespace string) {
		name := codexNamespaced(namespace, codexStr(tool["name"]))
		switch codexStr(tool["type"]) {
		case "namespace":
			inner, _ := tool["tools"].([]interface{})
			for _, raw := range inner {
				if member, ok := raw.(codexJSON); ok {
					addTool(member, codexStr(tool["name"]))
				}
			}
		case "function":
			if namespace != "" {
				namespaced[name] = [2]string{namespace, codexStr(tool["name"])}
			}
			function := codexJSON{"name": name, "description": codexStr(tool["description"])}
			if parameters, ok := tool["parameters"].(codexJSON); ok {
				function["parameters"] = parameters
			} else {
				function["parameters"] = codexJSON{"type": "object", "properties": codexJSON{}}
			}
			tools = append(tools, codexJSON{"type": "function", "function": function})
		case "custom":
			custom[name] = true
			description := codexStr(tool["description"])
			if format, ok := tool["format"].(codexJSON); ok && codexStr(format["definition"]) != "" {
				description += "\n\nThe input must follow this " + codexStr(format["syntax"]) + " grammar:\n" + codexStr(format["definition"])
			}
			tools = append(tools, codexJSON{"type": "function", "function": codexJSON{
				"name": name, "description": description,
				"parameters": codexJSON{
					"type":       "object",
					"properties": codexJSON{"input": codexJSON{"type": "string", "description": "The whole input of the tool, as plain text"}},
					"required":   []string{"input"},
				},
			}})
		}
		// Other kinds (web search, local shell, ...) are run by OpenAI's servers
		// or need the Responses API: they are not offered.
	}
	rawTools, _ := req["tools"].([]interface{})
	for _, raw := range rawTools {
		if tool, ok := raw.(codexJSON); ok {
			addTool(tool, "")
		}
	}

	chat = codexJSON{
		"model":          req["model"],
		"messages":       messages,
		"stream":         true,
		"stream_options": codexJSON{"include_usage": true},
	}
	if len(tools) > 0 {
		chat["tools"] = tools
		chat["tool_choice"] = "auto"
		if parallel, ok := req["parallel_tool_calls"].(bool); ok {
			chat["parallel_tool_calls"] = parallel
		}
	}
	if maxOutput > 0 {
		chat["max_tokens"] = maxOutput
	}
	return chat, known
}

func codexBridgeID(prefix string) string {
	buf := make([]byte, 12)
	rand.Read(buf)
	return prefix + "_" + hex.EncodeToString(buf)
}

// codexBridgeError answers the way the OpenAI API does, so Codex shows the message.
func codexBridgeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(codexJSON{"error": codexJSON{"message": message, "type": "invalid_request_error"}})
}

func handleCodexBridge(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		codexBridgeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if subtle.ConstantTimeCompare([]byte(token), []byte(codexBridgeToken)) != 1 {
		codexBridgeError(w, http.StatusUnauthorized, "this is the Codex bridge of Trustant: launch the app again from Trustant")
		return
	}
	var req codexJSON
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		codexBridgeError(w, http.StatusBadRequest, "invalid request: "+err.Error())
		return
	}
	// Read at every request: a change in Configure applies at once.
	cfg, err := loadTrustantConfig()
	if err != nil {
		codexBridgeError(w, http.StatusInternalServerError, "Trustant configuration not loaded: "+err.Error())
		return
	}
	model := codexStr(req["model"])
	maxOutput := 0
	if limits := cfg.Models[model]; limits != nil {
		maxOutput = limits.MaxOutput
	}
	chat, known := codexChatRequest(req, maxOutput)
	body, _ := json.Marshal(chat)
	if path := os.Getenv("TRUSTANT_CODEX_BRIDGE_DEBUG"); path != "" { // development only
		original, _ := json.Marshal(req)
		os.WriteFile(path, append(append(original, '\n'), body...), 0600)
	}
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPost, piBaseURL(cfg)+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		codexBridgeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("Accept", "text/event-stream")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		upstream.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := codexBridgeClient.Do(upstream)
	if err != nil {
		codexBridgeError(w, http.StatusBadGateway, "the configured AI does not answer: "+err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// The AI's own error, as it is: Codex shows it.
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		w.Write(data)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	codexStreamResponse(w, resp.Body, model, known)
}

// codexStreamResponse reads the Chat Completions stream and writes the
// Responses events Codex follows: the text as it comes, then every finished
// item (thinking, message, tool calls) and the usage.
func codexStreamResponse(w io.Writer, upstream io.Reader, model string, known codexTools) {
	flusher, _ := w.(http.Flusher)
	sequence := 0
	send := func(event string, payload codexJSON) {
		payload["type"] = event
		payload["sequence_number"] = sequence
		sequence++
		data, _ := json.Marshal(payload)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	responseID := codexBridgeID("resp")
	response := func(status string) codexJSON {
		return codexJSON{"id": responseID, "object": "response", "status": status, "model": model, "output": []interface{}{}}
	}
	send("response.created", codexJSON{"response": response("in_progress")})

	type toolCall struct {
		id, name string
		args     strings.Builder
	}
	var (
		text, thinking        strings.Builder
		textID, thinkingID    string
		textIndex, thinkIndex int
		calls                 []*toolCall
		nextIndex             int
		usage                 codexJSON
		streamErr             string
	)
	scanner := bufio.NewScanner(upstream)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		var chunk codexJSON
		if json.Unmarshal([]byte(data), &chunk) != nil {
			continue
		}
		if failure, ok := chunk["error"].(codexJSON); ok {
			streamErr = codexStr(failure["message"])
			break
		}
		if u, ok := chunk["usage"].(codexJSON); ok {
			usage = u
		}
		choices, _ := chunk["choices"].([]interface{})
		if len(choices) == 0 {
			continue
		}
		choice, _ := choices[0].(codexJSON)
		delta, _ := choice["delta"].(codexJSON)
		reasoning := codexStr(delta["reasoning_content"])
		if reasoning == "" {
			reasoning = codexStr(delta["reasoning"])
		}
		if reasoning != "" {
			if thinkingID == "" {
				thinkingID, thinkIndex = codexBridgeID("rs"), nextIndex
				nextIndex++
				send("response.output_item.added", codexJSON{"output_index": thinkIndex, "item": codexJSON{
					"id": thinkingID, "type": "reasoning", "summary": []interface{}{},
				}})
			}
			thinking.WriteString(reasoning)
			send("response.reasoning_summary_text.delta", codexJSON{
				"item_id": thinkingID, "output_index": thinkIndex, "summary_index": 0, "delta": reasoning,
			})
		}
		if content := codexStr(delta["content"]); content != "" {
			if textID == "" {
				textID, textIndex = codexBridgeID("msg"), nextIndex
				nextIndex++
				send("response.output_item.added", codexJSON{"output_index": textIndex, "item": codexJSON{
					"id": textID, "type": "message", "role": "assistant", "status": "in_progress", "content": []interface{}{},
				}})
			}
			text.WriteString(content)
			send("response.output_text.delta", codexJSON{
				"item_id": textID, "output_index": textIndex, "content_index": 0, "delta": content,
			})
		}
		deltas, _ := delta["tool_calls"].([]interface{})
		for _, raw := range deltas {
			part, _ := raw.(codexJSON)
			index := len(calls) - 1
			if n, ok := part["index"].(float64); ok {
				index = int(n)
			} else if codexStr(part["id"]) != "" || index < 0 {
				index = len(calls)
			}
			for len(calls) <= index {
				calls = append(calls, &toolCall{})
			}
			call := calls[index]
			if id := codexStr(part["id"]); id != "" {
				call.id = id
			}
			function, _ := part["function"].(codexJSON)
			if name := codexStr(function["name"]); name != "" {
				call.name = name
			}
			call.args.WriteString(codexStr(function["arguments"]))
		}
	}
	if err := scanner.Err(); err != nil && streamErr == "" {
		streamErr = err.Error()
	}
	if streamErr != "" {
		failed := response("failed")
		failed["error"] = codexJSON{"code": "server_error", "message": "the configured AI stopped: " + streamErr}
		send("response.failed", codexJSON{"response": failed})
		return
	}

	var output []interface{}
	done := func(index int, item codexJSON) {
		output = append(output, item)
		send("response.output_item.done", codexJSON{"output_index": index, "item": item})
	}
	if thinkingID != "" {
		done(thinkIndex, codexJSON{"id": thinkingID, "type": "reasoning",
			"summary": []interface{}{codexJSON{"type": "summary_text", "text": thinking.String()}}})
	}
	if textID != "" {
		done(textIndex, codexJSON{"id": textID, "type": "message", "role": "assistant", "status": "completed",
			"content": []interface{}{codexJSON{"type": "output_text", "text": text.String(), "annotations": []interface{}{}}}})
	}
	for _, call := range calls {
		if call.name == "" {
			continue
		}
		if call.id == "" {
			call.id = codexBridgeID("call")
		}
		arguments := call.args.String()
		if strings.TrimSpace(arguments) == "" {
			arguments = "{}"
		}
		item := codexJSON{"id": codexBridgeID("fc"), "type": "function_call", "status": "completed",
			"call_id": call.id, "name": call.name, "arguments": arguments}
		if original, ok := known.namespaced[call.name]; ok {
			item["namespace"], item["name"] = original[0], original[1]
		}
		if known.custom[call.name] {
			var parsed struct {
				Input string `json:"input"`
			}
			if json.Unmarshal([]byte(arguments), &parsed) != nil {
				parsed.Input = arguments
			}
			item = codexJSON{"id": codexBridgeID("ctc"), "type": "custom_tool_call", "status": "completed",
				"call_id": call.id, "name": call.name, "input": parsed.Input}
		}
		index := nextIndex
		nextIndex++
		send("response.output_item.added", codexJSON{"output_index": index, "item": item})
		done(index, item)
	}

	number := func(key string) int {
		n, _ := usage[key].(float64)
		return int(n)
	}
	completed := response("completed")
	completed["output"] = output
	completed["usage"] = codexJSON{
		"input_tokens":          number("prompt_tokens"),
		"input_tokens_details":  codexJSON{"cached_tokens": 0},
		"output_tokens":         number("completion_tokens"),
		"output_tokens_details": codexJSON{"reasoning_tokens": 0},
		"total_tokens":          number("total_tokens"),
	}
	send("response.completed", codexJSON{"response": completed})
}
