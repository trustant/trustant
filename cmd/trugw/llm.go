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

// llm.go is the only user of the Anthropic key (spec/392-custom-request.md).
// The gateway asks the AI itself with ask; the Pi of a throwaway container goes
// through handleMessages, on the internal port, with the token of its request in
// place of the key. The same port has a read-only npm registry.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

const (
	anthropicURL = "https://api.anthropic.com"
	npmURL       = "https://registry.npmjs.org"
	maxAIBody    = 32 << 20
)

// price is in dollars for a million tokens.
type price struct{ in, out, cacheRead, cacheWrite, cacheWrite1h float64 }

// prices are of platform.claude.com/docs/en/about-claude/pricing. A model that
// is not here cannot be used: its cost could not be limited.
var prices = map[string]price{
	"claude-opus-5-6":   {4, 20, 0.20, 5, 8},
	"claude-opus-5-5":   {4, 20, 0.20, 5, 8},
	"claude-sonnet-5-6": {2, 10, 0.10, 2.5, 4},
	"claude-sonnet-5-5": {2, 10, 0.10, 2.5, 4},
	// Together AI, docs.together.ai/docs/serverless-models and its /v1/models:
	// writing to the cache costs as the input.
	"deepseek-ai/DeepSeek-V4.1-Flash-1214": {0.24, 0.96, 0.0048, 0.24, 0.24},
	"deepseek-ai/DeepSeek-V4.1-Flash-1017": {0.30, 1.20, 0.006, 0.30, 0.30},
	"zai-org/GLM-5.3":                      {1.26, 3.96, 0.234, 1.26, 1.26},
	"zai-org/GLM-5.3-Flash":                {0.15, 0.50, 0.03, 0.15, 0.15},
	"moonshotai/Kimi-K3.1-Pro":             {2, 10, 0.20, 2, 2},
}

type usage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
	CacheWrite    int64 `json:"cache_creation_input_tokens"`
	CacheCreation struct {
		Hour int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

// merge keeps the highest counts: those of a stream only grow. But the input of
// the last event replaces that of the first, which for Together has the cached
// tokens in it.
func (u *usage) merge(v usage, last bool) {
	if last && v.Input+v.CacheRead+v.CacheWrite > 0 {
		u.Input, u.CacheRead, u.CacheWrite = 0, 0, 0
	}
	u.Input, u.Output = max(u.Input, v.Input), max(u.Output, v.Output)
	u.CacheRead, u.CacheWrite = max(u.CacheRead, v.CacheRead), max(u.CacheWrite, v.CacheWrite)
	u.CacheCreation.Hour = max(u.CacheCreation.Hour, v.CacheCreation.Hour)
}

func (p price) cost(u usage) float64 {
	hour := min(u.CacheCreation.Hour, u.CacheWrite)
	return (float64(u.Input)*p.in + float64(u.Output)*p.out + float64(u.CacheRead)*p.cacheRead +
		float64(u.CacheWrite-hour)*p.cacheWrite + float64(hour)*p.cacheWrite1h) / 1e6
}

var (
	// errNoCredit: nothing works until the operator does something.
	errNoCredit = errors.New("the AI refuses the key or has no credit")
	errAIBusy   = errors.New("the AI does not answer")
	errCost     = errors.New("the request reached its maximum cost")
	errAIAnswer = errors.New("the AI gave no usable answer")
)

// isAnswer: the AI did answer, but not what was asked, or it refused.
func isAnswer(err error) bool { return errors.Is(err, errAIAnswer) }

// aiError tells what an error answer of the API means.
func aiError(status int, body string) error {
	text := strings.ToLower(body)
	switch {
	case status == http.StatusUnauthorized, status == http.StatusPaymentRequired, status == http.StatusForbidden,
		strings.Contains(text, "credit balance is too low"), strings.Contains(text, "api usage limits"),
		strings.Contains(text, "enforced_spend_limit_reached"):
		return errNoCredit
	case status == http.StatusTooManyRequests, status == http.StatusRequestTimeout, status >= 500:
		return errAIBusy
	}
	return fmt.Errorf("the AI refused the call: HTTP %d", status)
}

type llm struct {
	key, model string
	price      price
	url, npm   string // overridden by the tests
	client     anthropic.Client
	http       *http.Client

	mu   sync.Mutex
	jobs map[string]*llmJob // by the hash of their token
}

func newLLM(key, model, url string) (*llm, error) {
	p, ok := prices[model]
	if !ok {
		return nil, fmt.Errorf("the price of the model %q is not known", model)
	}
	return &llm{key: key, model: model, price: p, url: url, npm: npmURL,
		client: anthropic.NewClient(option.WithAPIKey(key), option.WithBaseURL(url), option.WithMaxRetries(4)),
		http:   &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		jobs:   map[string]*llmJob{}}, nil
}

// llmJob is the spending of one request, and its throwaway container while
// there is one.
type llmJob struct {
	ctx    context.Context
	cancel context.CancelCauseFunc
	max    float64
	save   func(cost float64) // keeps what is spent over a restart; may be nil
	turn   sync.Mutex         // one call at a time: the next one knows what is left
	last   []byte             // the call before, if its prefix is in the cache; under turn
	lastAt time.Time

	mu            sync.Mutex
	cost          float64
	input, cached int64 // tokens; those read from the cache are in both

	customRun
}

func (j *llmJob) spend(c float64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.cost += c
	if j.save != nil {
		j.save(j.cost)
	}
}

func (l *llm) charge(j *llmJob, u usage) {
	j.spend(l.price.cost(u))
	j.mu.Lock()
	defer j.mu.Unlock()
	j.input += u.Input + u.CacheRead + u.CacheWrite
	j.cached += u.CacheRead
}

// reserve is the part of the maximum that Pi cannot spend: the review needs it.
const reserve = 0.15

// cacheOrder gives the parts of a call in the order of the cache, whatever the
// order of the JSON keys (Pi has the messages first).
func cacheOrder(raw []byte) []byte {
	var b struct{ Tools, System, Messages json.RawMessage }
	if json.Unmarshal(raw, &b) != nil {
		return raw // refused later
	}
	return slices.Concat(b.Tools, b.System, b.Messages)
}

// inputCost is the most the input of a call can cost, at about 3 characters a
// token. What repeats the call before is read from the cache, which lasts 5
// minutes; the rest is written to it. full is without the cache.
func (l *llm) inputCost(j *llmJob, raw []byte) (likely, full float64) {
	same := 0
	if time.Since(j.lastAt) < 4*time.Minute {
		for same < min(len(raw), len(j.last)) && raw[same] == j.last[same] {
			same++
		}
	}
	dollars := func(chars int, price float64) float64 { return float64(chars) / 3 * price / 1e6 }
	return dollars(same, l.price.cacheRead) + dollars(len(raw)-same, l.price.cacheWrite1h), dollars(len(raw), l.price.cacheWrite)
}

// bill is for the operators.
func (j *llmJob) bill() string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return fmt.Sprintf("$%.2f, %d input tokens, %d%% from the cache", j.cost, j.input, 100*j.cached/max(1, j.input))
}

func (j *llmJob) spent() float64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.cost
}

// grant gives a token to the container of a job; revoke must be called.
func (l *llm) grant(j *llmJob) (token string, revoke func()) {
	token = randomToken()
	key := hashToken(token)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.jobs[key] = j
	return token, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		delete(l.jobs, key)
	}
}

// job is the one whose token the call has.
func (l *llm) job(r *http.Request) *llmJob {
	token := r.Header.Get("X-Api-Key")
	if token == "" {
		token = bearer(r)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.jobs[hashToken(token)]
}

const answerTool = "answer"

// ask is one question of the gateway itself, whose answer has the form of schema:
// with structured outputs for Claude; the others do not have them, so their
// answer is the input of a tool that they must call and that does nothing.
// Anything but a complete answer is an error.
func (l *llm) ask(ctx context.Context, j *llmJob, system, question string, schema map[string]any, answer any) error {
	j.turn.Lock()
	defer j.turn.Unlock()
	claude := strings.HasPrefix(l.model, "claude-")
	bad := errAIAnswer
	for range 2 {
		left := j.max - j.spent() - float64(len(system)+len(question))/3*l.price.in/1e6
		most := int64(16000)
		if !claude { // they think longer
			most = 48000
		}
		room := min(most, int64(left/l.price.out*1e6))
		if room < minOutput {
			return errCost
		}
		params := anthropic.MessageNewParams{
			Model: l.model, MaxTokens: room,
			System:       []anthropic.TextBlockParam{{Text: system}},
			OutputConfig: anthropic.OutputConfigParam{Effort: anthropic.OutputConfigEffortHigh},
			Messages:     []anthropic.MessageParam{anthropic.NewUserMessage(anthropic.NewTextBlock(question))},
		}
		want := anthropic.StopReasonEndTurn
		if claude {
			params.OutputConfig.Format = anthropic.JSONOutputFormatParam{Schema: schema}
		} else {
			want = anthropic.StopReasonToolUse
			params.Thinking = anthropic.ThinkingConfigParamUnion{OfAdaptive: &anthropic.ThinkingConfigAdaptiveParam{}}
			params.Tools = []anthropic.ToolUnionParam{{OfTool: &anthropic.ToolParam{Name: answerTool, Description: anthropic.String("Gives your answer. Call it once."),
				InputSchema: anthropic.ToolInputSchemaParam{Properties: schema["properties"], Required: schema["required"].([]string), ExtraFields: map[string]any{"additionalProperties": false}}}}}
			params.ToolChoice = anthropic.ToolChoiceParamOfTool(answerTool)
		}
		resp, err := l.client.Messages.New(ctx, params, option.WithRequestTimeout(15*time.Minute))
		if err != nil {
			var api *anthropic.Error
			if errors.As(err, &api) {
				log.Printf("AI: HTTP %d %s", api.StatusCode, api.Message)
				return aiError(api.StatusCode, api.RawJSON())
			}
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			log.Printf("AI: %v", err)
			return errAIBusy
		}
		var u usage
		u.Input, u.Output, u.CacheRead, u.CacheWrite = resp.Usage.InputTokens, resp.Usage.OutputTokens, resp.Usage.CacheReadInputTokens, resp.Usage.CacheCreationInputTokens
		l.charge(j, u)
		if resp.StopReason == anthropic.StopReasonSchemaEnforcementFailed {
			continue
		}
		if resp.StopReason != want { // refusal, max_tokens...
			bad = fmt.Errorf("%w: it stopped with %s", errAIAnswer, resp.StopReason)
			log.Printf("AI: %v, %d tokens", bad, u.Output)
			if !claude && resp.StopReason != anthropic.StopReasonRefusal {
				continue
			}
			return bad
		}
		var text strings.Builder
		for _, block := range resp.Content {
			switch b := block.AsAny().(type) {
			case anthropic.TextBlock:
				if claude {
					text.WriteString(b.Text)
				}
			case anthropic.ToolUseBlock:
				if b.Name == answerTool {
					text.Write(b.Input)
				}
			}
		}
		dec := json.NewDecoder(strings.NewReader(text.String()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(answer); err != nil {
			bad = fmt.Errorf("%w: %v", errAIAnswer, err)
			log.Printf("AI: %v, %d tokens", bad, u.Output)
			if !claude { // nothing makes its answer follow the schema: once more
				continue
			}
			return bad
		}
		return nil
	}
	return bad
}

// ---------------------------------------------------------------------------
// The proxy for Pi
// ---------------------------------------------------------------------------

func aiRefuse(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, obj{"type": "error", "error": obj{"type": "invalid_request_error", "message": message}})
}

var betaPattern = regexp.MustCompile(`^[a-z0-9-]+(,\s*[a-z0-9-]+)*$`)

func (l *llm) handleMessages(w http.ResponseWriter, r *http.Request) {
	j := l.job(r)
	if j == nil {
		aiRefuse(w, http.StatusUnauthorized, "this token is not valid, or is not valid any more")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAIBody))
	if err != nil {
		aiRefuse(w, http.StatusRequestEntityTooLarge, "the request is too large")
		return
	}
	j.turn.Lock()
	defer j.turn.Unlock()
	prompt := cacheOrder(raw)
	input, full := l.inputCost(j, prompt)
	left := j.max*(1-reserve) - j.spent() - input
	if full > j.max { // without the cache, this call alone could cost more than the request
		left = 0
	}
	body, err := filterMessages(raw, l.model, int64(left/l.price.out*1e6))
	if err != nil {
		if errors.Is(err, errCost) {
			j.cancel(errCost)
		}
		aiRefuse(w, http.StatusBadRequest, err.Error())
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer context.AfterFunc(j.ctx, cancel)() // the request is over: so is this call
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url+"/v1/messages?beta=true", bytes.NewReader(body))
	if err != nil {
		aiRefuse(w, http.StatusInternalServerError, "bad address")
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", l.key)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	if beta := strings.Join(r.Header.Values("Anthropic-Beta"), ","); betaPattern.MatchString(beta) {
		req.Header.Set("Anthropic-Beta", beta)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		log.Printf("AI: %v", err)
		aiRefuse(w, http.StatusBadGateway, "the AI does not answer")
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Request-Id", "Retry-After"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if resp.StatusCode != http.StatusOK {
		text, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err := aiError(resp.StatusCode, string(text)); errors.Is(err, errNoCredit) {
			log.Printf("AI: HTTP %d, no credit or a refused key", resp.StatusCode)
			j.cancel(errNoCredit)
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(text)
		return
	}
	w.WriteHeader(http.StatusOK)
	u, sent, complete := relay(w, resp.Body, strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream"))
	if !complete { // cut short: what was generated is charged all the same
		if u.Input+u.CacheRead+u.CacheWrite == 0 {
			j.spend(full)
		}
		u.Output = max(u.Output, sent/3)
	}
	l.charge(j, u)
	j.last, j.lastAt = nil, time.Now()
	if u.CacheRead+u.CacheWrite > 0 {
		j.last = prompt
	}
}

// relay copies an answer, and reads in it what it used.
func relay(w http.ResponseWriter, from io.Reader, stream bool) (u usage, sent int64, complete bool) {
	if !stream {
		data, err := io.ReadAll(from)
		w.Write(data)
		var m struct{ Usage usage }
		complete = err == nil && json.Unmarshal(data, &m) == nil
		return m.Usage, int64(len(data)), complete
	}
	flush := http.NewResponseController(w)
	lines := bufio.NewReaderSize(from, 64<<10)
	for {
		line, err := lines.ReadBytes('\n')
		sent += int64(len(line))
		if data, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			var ev struct {
				Type    string
				Usage   usage
				Message struct{ Usage usage }
			}
			if json.Unmarshal(data, &ev) == nil {
				u.merge(ev.Usage, true)
				u.merge(ev.Message.Usage, false)
				complete = complete || ev.Type == "message_stop"
			}
		}
		if _, werr := w.Write(line); werr != nil {
			return u, sent, complete
		}
		if len(bytes.TrimSpace(line)) == 0 {
			flush.Flush()
		}
		if err != nil {
			return u, sent, complete
		}
	}
}

// What a call may have. No mcp_servers and no container: they work on
// Anthropic's side, where there is the internet Pi does not have.
var messageKeys = map[string]bool{"max_tokens": true, "messages": true, "model": true, "output_config": true, "stream": true,
	"system": true, "thinking": true, "tools": true, "tool_choice": true, "cache_control": true, "metadata": true,
	"stop_sequences": true, "context_management": true}

const minOutput = 2000 // tokens: with less left the work cannot go on

// filterMessages checks a call, sets the model and limits the answer to
// maxOutput tokens. All the rest stays as it is, byte by byte: the blocks the
// model signed must come back to it unchanged.
func filterMessages(raw []byte, model string, maxOutput int64) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	checked, err := strictJSON(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("more than one JSON value")
	}
	top, ok := checked.(map[string]any)
	if !ok {
		return nil, errors.New("the body must be an object")
	}
	for k := range top {
		if !messageKeys[k] {
			return nil, fmt.Errorf("%s is not allowed here", k)
		}
	}
	if tools, ok := top["tools"]; ok {
		list, ok := tools.([]any)
		if !ok {
			return nil, errors.New("tools must be a list")
		}
		for _, t := range list {
			tool, _ := t.(map[string]any)
			if kind, has := tool["type"]; tool == nil || (has && kind != "custom") {
				return nil, errors.New("only tools that run in the container are allowed")
			}
		}
	}
	if err := checkBlocks(checked); err != nil {
		return nil, err
	}
	if maxOutput < minOutput {
		return nil, errCost
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	var asked int64
	if json.Unmarshal(body["max_tokens"], &asked) != nil || asked < 1 {
		return nil, errors.New("max_tokens must be a positive number")
	}
	body["max_tokens"] = fmt.Appendf(nil, "%d", min(asked, maxOutput))
	body["model"] = fmt.Appendf(nil, "%q", model)
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	err = enc.Encode(body)
	return out.Bytes(), err
}

var serverType = regexp.MustCompile(`_\d{8}$`)

// checkBlocks refuses, at any depth, what Anthropic would run or fetch. What a
// tool of the container gets or declares is only data.
func checkBlocks(v any) error {
	switch v := v.(type) {
	case []any:
		for _, e := range v {
			if err := checkBlocks(e); err != nil {
				return err
			}
		}
	case map[string]any:
		kind, _ := v["type"].(string)
		switch {
		case serverType.MatchString(kind), strings.HasPrefix(kind, "mcp_"), kind == "server_tool_use", kind == "container_upload",
			kind == "url", kind == "file":
			return fmt.Errorf("%s is not allowed here", kind)
		}
		for k, e := range v {
			if k == "input_schema" || (k == "input" && kind == "tool_use") {
				continue
			}
			if err := checkBlocks(e); err != nil {
				return err
			}
		}
	}
	return nil
}

// strictJSON decodes a value, refusing repeated keys: the two sides could each
// read another one.
func strictJSON(dec *json.Decoder) (any, error) {
	t, err := dec.Token()
	if err != nil {
		return nil, errors.New("the body is not JSON")
	}
	switch t {
	case json.Delim('{'):
		out := map[string]any{}
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, errors.New("the body is not JSON")
			}
			key, _ := k.(string)
			if _, twice := out[key]; twice {
				return nil, fmt.Errorf("%q is there twice", key)
			}
			if out[key], err = strictJSON(dec); err != nil {
				return nil, err
			}
		}
		_, err = dec.Token()
		return out, err
	case json.Delim('['):
		out := []any{}
		for dec.More() {
			v, err := strictJSON(dec)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		_, err = dec.Token()
		return out, err
	}
	return t, nil
}

// ---------------------------------------------------------------------------
// npm
// ---------------------------------------------------------------------------

// A package, one of its versions, or the archive of one.
var npmPattern = regexp.MustCompile(`^/(@[A-Za-z0-9~_.-]+(/|%2[fF]))?[A-Za-z0-9~_][A-Za-z0-9~_.-]*(/-/[A-Za-z0-9~_.+-]+\.tgz|/[A-Za-z0-9_.+-]+)?$`)

// handleNPM is at the root, where npm looks for the archives of a registry.
func (l *llm) handleNPM(w http.ResponseWriter, r *http.Request) {
	if l.job(r) == nil {
		http.Error(w, "this token is not valid", http.StatusUnauthorized)
		return
	}
	path := r.URL.EscapedPath()
	if !npmPattern.MatchString(path) || r.URL.RawQuery != "" || strings.Contains(path, "..") {
		http.NotFound(w, r)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, l.npm+path, nil)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if accept := r.Header.Get("Accept"); accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := l.http.Do(req)
	if err != nil {
		http.Error(w, "the npm registry does not answer", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, resp.Body)
}
