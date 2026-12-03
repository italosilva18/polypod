package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"
	"github.com/openai/openai-go/v3/responses"
)

// TokenSource supplies a fresh ChatGPT OAuth access token. The concrete
// implementation refreshes and persists rotating tokens when necessary.
type TokenSource func(context.Context) (string, error)

// ChatGPT uses the official Responses API with a Sign in with ChatGPT token.
// It is only a model backend: all tool execution remains inside Polypod.
type ChatGPT struct {
	tokenSource  TokenSource
	streamOnceFn func(context.Context, ChatRequest, StreamCallback, func(int64, *ToolCall)) (*ChatResponse, error)
	retryBackoff time.Duration
	baseURL      string
	httpClient   *http.Client
}

var defaultChatGPTHTTPClient = &http.Client{
	Transport: &sseKeepAliveSanitizingTransport{base: http.DefaultTransport},
}

func (p *ChatGPT) streamingHTTPClient() *http.Client {
	if p.httpClient == nil {
		return defaultChatGPTHTTPClient
	}
	if _, ok := p.httpClient.Transport.(*sseKeepAliveSanitizingTransport); ok {
		return p.httpClient
	}
	base := p.httpClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	clone := *p.httpClient
	clone.Transport = &sseKeepAliveSanitizingTransport{base: base}
	return &clone
}

// sseKeepAliveSanitizingTransport strips SSE comment/keepalive and empty
// events before openai-go's ssestream decoder reads them. openai-go v3.22
// dispatches empty Event.Data on blank lines following ": keep-alive" comments
// or bare keepalive frames, which causes json.Unmarshal to fail with
// "unexpected end of JSON input" mid-stream during long reasoning turns.
//
// Importantly, ChatGPT's Responses API endpoint frequently omits the
// Content-Type response header ("") on HTTP 200 SSE streams while openai-go's
// ssestream.NewDecoder still falls back to eventStreamDecoder; therefore we
// sanitize whenever StatusCode is 2xx and Content-Type is empty or SSE.
type sseKeepAliveSanitizingTransport struct {
	base http.RoundTripper
}

type chatGPTStreamDiagKey struct{}

type chatGPTStreamDiag struct {
	mu               sync.Mutex
	statusCode       int
	proto            string
	contentType      string
	requestID        string
	cfRay            string
	sanitized        bool
	bytesRead        int64
	eventsForwarded  int
	commentsSkipped  int
	emptyDropped     int
	nonJSONDropped   int
	lastEvent        string
	eofTruncated     bool
	badDataLen       int
	badFirstByte     string
	badLastByte      string
}

func (d *chatGPTStreamDiag) snapshot() []any {
	if d == nil {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	attrs := []any{
		"status", d.statusCode,
		"proto", d.proto,
		"content_type", d.contentType,
		"sanitized", d.sanitized,
		"bytes_read", d.bytesRead,
		"events_forwarded", d.eventsForwarded,
		"comments_skipped", d.commentsSkipped,
		"empty_dropped", d.emptyDropped,
		"non_json_dropped", d.nonJSONDropped,
		"last_event", d.lastEvent,
		"eof_truncated", d.eofTruncated,
	}
	if d.requestID != "" {
		attrs = append(attrs, "request_id", d.requestID)
	}
	if d.cfRay != "" {
		attrs = append(attrs, "cf_ray", d.cfRay)
	}
	if d.badDataLen > 0 {
		attrs = append(attrs, "bad_data_len", d.badDataLen, "bad_first_byte", d.badFirstByte, "bad_last_byte", d.badLastByte)
	}
	return attrs
}

func shouldSanitizeSSEResponse(resp *http.Response) bool {
	if resp == nil || resp.Body == nil || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Type")))
	return ct == "" || strings.Contains(ct, "text/event-stream")
}

func (t *sseKeepAliveSanitizingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err != nil || resp == nil || resp.Body == nil {
		return resp, err
	}
	diag, _ := req.Context().Value(chatGPTStreamDiagKey{}).(*chatGPTStreamDiag)
	sanitized := shouldSanitizeSSEResponse(resp)
	if diag != nil {
		diag.mu.Lock()
		diag.statusCode = resp.StatusCode
		diag.proto = resp.Proto
		diag.contentType = resp.Header.Get("Content-Type")
		diag.requestID = resp.Header.Get("X-Request-Id")
		diag.cfRay = resp.Header.Get("Cf-Ray")
		diag.sanitized = sanitized
		diag.mu.Unlock()
	}
	if sanitized {
		resp.Body = newSSESanitizingReaderWithDiag(resp.Body, diag)
	}
	return resp, nil
}

type sseSanitizingReader struct {
	rc           io.ReadCloser
	br           *bufio.Reader
	diag         *chatGPTStreamDiag
	eventBuf     bytes.Buffer
	dataBuf      bytes.Buffer
	currentEvent string
	hasData      bool
	seenLine     bool
	pending      []byte
	eof          bool
	readErr      error
}

func newSSESanitizingReader(rc io.ReadCloser) io.ReadCloser {
	return newSSESanitizingReaderWithDiag(rc, nil)
}

func newSSESanitizingReaderWithDiag(rc io.ReadCloser, diag *chatGPTStreamDiag) io.ReadCloser {
	return &sseSanitizingReader{
		rc:   rc,
		br:   bufio.NewReaderSize(rc, 64*1024),
		diag: diag,
	}
}

func (r *sseSanitizingReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.readErr != nil {
			return 0, r.readErr
		}
		if r.eof {
			return 0, io.EOF
		}
		line, err := r.br.ReadBytes('\n')
		if len(line) > 0 {
			if r.diag != nil {
				r.diag.mu.Lock()
				r.diag.bytesRead += int64(len(line))
				r.diag.mu.Unlock()
			}
			r.consumeLine(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				r.eof = true
				r.flushEvent(true)
			} else {
				r.readErr = err
			}
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	if len(r.pending) == 0 {
		r.pending = nil
	}
	return n, nil
}

func (r *sseSanitizingReader) consumeLine(line []byte) {
	if !r.seenLine {
		r.seenLine = true
		line = bytes.TrimPrefix(line, []byte{0xEF, 0xBB, 0xBF})
	}
	trimmed := bytes.TrimRight(line, "\r\n")
	if len(trimmed) == 0 {
		r.flushEvent(false)
		return
	}
	// SSE comment lines (e.g. ": keep-alive", ": ping", ":") carry no data.
	if trimmed[0] == ':' {
		if r.diag != nil {
			r.diag.mu.Lock()
			r.diag.commentsSkipped++
			r.diag.mu.Unlock()
		}
		return
	}
	if bytes.HasPrefix(trimmed, []byte("event:")) {
		r.currentEvent = strings.TrimSpace(string(trimmed[len("event:"):]))
	} else if bytes.HasPrefix(trimmed, []byte("data:")) {
		val := trimmed[len("data:"):]
		if len(val) > 0 && val[0] == ' ' {
			val = val[1:]
		}
		if len(bytes.TrimSpace(val)) > 0 {
			r.hasData = true
		}
		r.dataBuf.Write(val)
		r.dataBuf.WriteByte('\n')
	}
	r.eventBuf.Write(trimmed)
	r.eventBuf.WriteByte('\n')
}

func safeByteTag(b byte) string {
	if b >= 32 && b <= 126 {
		return fmt.Sprintf("%q(0x%02x)", b, b)
	}
	return fmt.Sprintf("0x%02x", b)
}

func (r *sseSanitizingReader) resetEvent() {
	r.eventBuf.Reset()
	r.dataBuf.Reset()
	r.currentEvent = ""
	r.hasData = false
}

func (r *sseSanitizingReader) flushEvent(atEOF bool) {
	if !r.hasData {
		if r.diag != nil && (r.eventBuf.Len() > 0 || !atEOF) {
			r.diag.mu.Lock()
			r.diag.emptyDropped++
			r.diag.mu.Unlock()
		}
		r.resetEvent()
		return
	}
	payload := bytes.TrimSpace(r.dataBuf.Bytes())
	isDone := bytes.HasPrefix(payload, []byte("[DONE]"))
	if !isDone && !json.Valid(payload) {
		if !atEOF && len(payload) > 0 && payload[0] != '{' && payload[0] != '[' {
			// Drop non-JSON mid-stream keepalive/ping data frames (e.g. "data: ping").
			if r.diag != nil {
				r.diag.mu.Lock()
				r.diag.nonJSONDropped++
				r.diag.mu.Unlock()
			}
			r.resetEvent()
			return
		}
		if r.diag != nil {
			firstTag, lastTag := "", ""
			if len(payload) > 0 {
				firstTag = safeByteTag(payload[0])
				lastTag = safeByteTag(payload[len(payload)-1])
			}
			r.diag.mu.Lock()
			r.diag.eofTruncated = atEOF
			r.diag.badDataLen = len(payload)
			r.diag.badFirstByte = firstTag
			r.diag.badLastByte = lastTag
			r.diag.mu.Unlock()
		}
		evName := r.currentEvent
		r.resetEvent()
		r.readErr = fmt.Errorf("truncated or malformed SSE JSON frame (eof=%v event=%q len=%d): %w", atEOF, evName, len(payload), io.ErrUnexpectedEOF)
		return
	}
	if r.diag != nil {
		evName := r.currentEvent
		if isDone {
			evName = "[DONE]"
		} else if evName == "" {
			var hdr struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(payload, &hdr) == nil && hdr.Type != "" {
				evName = hdr.Type
			}
		}
		r.diag.mu.Lock()
		r.diag.eventsForwarded++
		if evName != "" {
			r.diag.lastEvent = evName
		}
		r.diag.mu.Unlock()
	}
	// Ensure trailing blank line so ssestream.eventStreamDecoder dispatches
	// the buffered event immediately (including final events right before EOF).
	r.eventBuf.WriteByte('\n')
	if atEOF || r.eventBuf.Len() > 0 {
		r.pending = append(r.pending[:0], r.eventBuf.Bytes()...)
	}
	r.resetEvent()
}

func (r *sseSanitizingReader) Close() error {
	return r.rc.Close()
}

func NewChatGPT(tokenSource TokenSource) *ChatGPT { return &ChatGPT{tokenSource: tokenSource} }

func (p *ChatGPT) Name() string                   { return "chatgpt" }
func (p *ChatGPT) SupportsVision() bool           { return true }
func (p *ChatGPT) SupportsTools() bool            { return true }
func (p *ChatGPT) SupportsStructuredOutput() bool { return false }

func (p *ChatGPT) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	// ChatGPT plan sharing requires every Responses request to stream through
	// its terminal response.completed event, even for synchronous Poly callers.
	return p.ChatStream(ctx, req, nil)
}

func (p *ChatGPT) ChatStream(ctx context.Context, req ChatRequest, callback StreamCallback) (*ChatResponse, error) {
	return p.chatStream(ctx, req, callback, nil)
}

// ChatStreamWithCompletedCalls exposes finalized function calls to the AI
// runtime before the response ends. It is deliberately opt-in: a Failover
// provider continues to use ChatStream, so an incomplete provider response
// cannot cause tools to run before its fallback decision.
func (p *ChatGPT) ChatStreamWithCompletedCalls(
	ctx context.Context,
	req ChatRequest,
	callback StreamCallback,
	itemReady func(index int64, call *ToolCall),
) (*ChatResponse, error) {
	return p.chatStream(ctx, req, callback, itemReady)
}

func (p *ChatGPT) chatStream(
	ctx context.Context,
	req ChatRequest,
	callback StreamCallback,
	itemReady func(index int64, call *ToolCall),
) (*ChatResponse, error) {
	streamFn := p.streamOnceFn
	if streamFn == nil {
		streamFn = p.chatStreamOnce
	}
	baseDelay := p.retryBackoff
	if baseDelay <= 0 {
		baseDelay = 500 * time.Millisecond
	}
	const maxAttempts = 4
	rotatedAccount := false
	var lastErr error
	for attempt := 0; attempt < maxAttempts; attempt++ {
		emitted := false
		wrappedCallback := callback
		if callback != nil {
			wrappedCallback = func(d StreamDelta) {
				if d.Content != "" || len(d.ToolCalls) > 0 || d.Done {
					emitted = true
				}
				callback(d)
			}
		}
		var wrappedItemReady func(int64, *ToolCall)
		if itemReady != nil {
			wrappedItemReady = func(idx int64, call *ToolCall) {
				// Only mark emitted when a real function call is dispatched;
				// non-function placeholders (call == nil) have no side effects.
				if call != nil {
					emitted = true
				}
				itemReady(idx, call)
			}
		}
		resp, err := streamFn(ctx, req, wrappedCallback, wrappedItemReady)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if emitted || ctx.Err() != nil {
			return nil, err
		}
		if !rotatedAccount && p.tokenSource != nil && IsRateLimitError(err) {
			if _, rotated := tryRotateAccount("chatgpt"); rotated {
				rotatedAccount = true
				continue
			}
		}
		if !isRetryableChatGPTStreamError(err) || attempt+1 >= maxAttempts {
			return nil, err
		}
		delay := baseDelay << attempt
		if retryAfter := chatGPTRetryAfter(err); retryAfter > delay {
			delay = retryAfter
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func chatGPTRetryAfter(err error) time.Duration {
	var apiErr *openai.Error
	if !errors.As(err, &apiErr) || apiErr.Response == nil {
		return 0
	}
	val := strings.TrimSpace(apiErr.Response.Header.Get("Retry-After"))
	if val == "" {
		return 0
	}
	secs, convErr := strconv.Atoi(val)
	if convErr != nil || secs <= 0 {
		return 0
	}
	if secs > 10 {
		secs = 10
	}
	return time.Duration(secs) * time.Second
}

func isRetryableChatGPTStreamError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrProviderUnavailable) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || IsRateLimitError(err) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, nonRetry := range []string{"400", "401", "403", "404", "invalid_request", "invalid request", "unauthorized", "forbidden", "content_policy", "safety"} {
		if strings.Contains(msg, nonRetry) {
			return false
		}
	}
	for _, retryable := range []string{
		"429", "500", "502", "503", "504",
		"server_error", "server error", "rate limit", "too many requests",
		"temporarily unavailable", "overloaded", "connection reset", "broken pipe",
		"eof", "unexpected end of json input", "received error while streaming",
		"stream error", "terminou com status incomplete", "timeout", "tls handshake",
	} {
		if strings.Contains(msg, retryable) {
			return true
		}
	}
	return false
}

func (p *ChatGPT) chatStreamOnce(
	ctx context.Context,
	req ChatRequest,
	callback StreamCallback,
	itemReady func(index int64, call *ToolCall),
) (*ChatResponse, error) {
	started := time.Now()
	diag := &chatGPTStreamDiag{}
	streamCtx := context.WithValue(ctx, chatGPTStreamDiagKey{}, diag)
	client, params, err := p.request(streamCtx, req)
	if err != nil {
		return nil, err
	}
	stream := client.Responses.NewStreaming(streamCtx, params)
	defer stream.Close()

	var final *responses.Response
	var text strings.Builder
	var items []responses.ResponseOutputItemUnion
	type streamedItem struct {
		item  responses.ResponseOutputItemUnion
		index int64
	}
	itemByID := make(map[string]streamedItem)
	for stream.Next() {
		event := stream.Current()
		switch event.Type {
		case "response.output_item.added":
			added := event.AsResponseOutputItemAdded()
			if added.Item.Type == "function_call" {
				itemByID[added.Item.ID] = streamedItem{item: added.Item, index: added.OutputIndex}
			} else if itemReady != nil {
				// Non-function items have no local tool barrier.
				itemReady(added.OutputIndex, nil)
			}
		case "response.function_call_arguments.done":
			if itemReady != nil {
				done := event.AsResponseFunctionCallArgumentsDone()
				tracked, ok := itemByID[done.ItemID]
				item := tracked.item
				name := done.Name
				if name == "" {
					name = item.Name
				}
				if ok && tracked.index == done.OutputIndex && item.CallID != "" && name != "" && (item.Name == "" || item.Name == name) {
					itemReady(done.OutputIndex, &ToolCall{ID: item.CallID, Name: name, Arguments: done.Arguments})
				}
			}
		case "response.output_text.delta":
			text.WriteString(event.Delta)
			if callback != nil {
				callback(StreamDelta{Content: event.Delta})
			}
		case "response.output_item.done":
			completed := event.AsResponseOutputItemDone()
			item := completed.Item
			if item.Type != "" {
				items = append(items, item)
			}
			if itemReady != nil {
				if item.Type == "function_call" && item.CallID != "" && item.Name != "" {
					itemReady(completed.OutputIndex, &ToolCall{ID: item.CallID, Name: item.Name, Arguments: item.Arguments})
				} else if item.Type != "function_call" {
					itemReady(completed.OutputIndex, nil)
				}
			}
		case "error":
			if event.Code == "server_error" || event.Code == "rate_limit_exceeded" {
				return nil, fmt.Errorf("ChatGPT Responses error (%s): %s: %w", event.Code, event.Message, ErrProviderUnavailable)
			}
			if event.Message != "" {
				return nil, fmt.Errorf("ChatGPT Responses stream error (%s): %s", event.Code, event.Message)
			}
			return nil, fmt.Errorf("ChatGPT Responses stream error (%s)", event.Code)
		case "response.completed", "response.failed", "response.incomplete":
			if event.Response.ID != "" {
				copy := event.Response
				final = &copy
			}
		}
	}
	if err := stream.Err(); err != nil {
		attrs := append([]any{"elapsed_ms", time.Since(started).Milliseconds(), "model", req.Model, "messages", len(req.Messages), "tools", len(req.Tools), "error", err.Error()}, diag.snapshot()...)
		slog.Warn("chatgpt responses stream failed", attrs...)
		return nil, fmt.Errorf("ChatGPT Responses stream: %w", err)
	}
	if final == nil {
		attrs := append([]any{"elapsed_ms", time.Since(started).Milliseconds(), "model", req.Model, "messages", len(req.Messages), "tools", len(req.Tools), "error", "no_final_response"}, diag.snapshot()...)
		slog.Warn("chatgpt responses stream ended without final response", attrs...)
		return nil, fmt.Errorf("ChatGPT Responses stream terminou sem resposta final: %w", io.ErrUnexpectedEOF)
	}
	if final.Status != responses.ResponseStatusCompleted {
		if final.Error.Code == responses.ResponseErrorCodeServerError || final.Error.Code == responses.ResponseErrorCodeRateLimitExceeded {
			return nil, fmt.Errorf("ChatGPT Responses %s: %w", final.Error.Code, ErrProviderUnavailable)
		}
		if final.Error.Message != "" {
			return nil, fmt.Errorf("ChatGPT Responses %s: %s", final.Status, final.Error.Message)
		}
		return nil, fmt.Errorf("ChatGPT Responses terminou com status %s", final.Status)
	}
	if len(final.Output) == 0 && len(items) > 0 {
		final.Output = items
	}
	parsed := parseChatGPTResponse(final)
	if parsed.Content == "" {
		parsed.Content = text.String()
	}
	if callback != nil {
		callback(StreamDelta{Done: true})
	}
	return parsed, nil
}

func (p *ChatGPT) request(ctx context.Context, req ChatRequest) (*openai.Client, responses.ResponseNewParams, error) {
	token, err := p.tokenSource(ctx)
	if err != nil {
		return nil, responses.ResponseNewParams{}, errors.Join(ErrProviderUnavailable, err)
	}
	baseURL := p.baseURL
	if baseURL == "" {
		baseURL = "https://api.openai.com/v1"
	}
	client := openai.NewClient(
		option.WithAPIKey(token),
		option.WithBaseURL(baseURL),
		option.WithHTTPClient(p.streamingHTTPClient()),
	)
	input, instructions := translateChatGPTMessages(req.Messages)
	params := responses.ResponseNewParams{
		Model: req.Model,
		Input: responses.ResponseNewParamsInputUnion{OfInputItemList: input},
		Store: openai.Opt(false),
	}
	if instructions != "" {
		params.Instructions = openai.Opt(instructions)
	}
	if len(req.Tools) > 0 {
		params.Tools = translateChatGPTTools(req.Tools)
	}
	return &client, params, nil
}

func translateChatGPTMessages(messages []Message) (responses.ResponseInputParam, string) {
	input := make(responses.ResponseInputParam, 0, len(messages))
	var instructions strings.Builder
	for _, msg := range messages {
		switch msg.Role {
		case "system", "developer":
			if instructions.Len() > 0 {
				instructions.WriteString("\n\n")
			}
			instructions.WriteString(msg.Content)
		case "assistant":
			if msg.Content != "" {
				input = append(input, responses.ResponseInputItemUnionParam{OfMessage: &responses.EasyInputMessageParam{
					Role:    responses.EasyInputMessageRoleAssistant,
					Content: responses.EasyInputMessageContentUnionParam{OfString: openai.Opt(msg.Content)},
				}})
			}
			for _, tc := range msg.ToolCalls {
				input = append(input, responses.ResponseInputItemUnionParam{OfFunctionCall: &responses.ResponseFunctionToolCallParam{
					CallID: tc.ID, Name: tc.Name, Arguments: tc.Arguments,
				}})
			}
		case "tool":
			input = append(input, responses.ResponseInputItemUnionParam{OfFunctionCallOutput: &responses.ResponseInputItemFunctionCallOutputParam{
				CallID: msg.ToolCallID,
				Output: responses.ResponseInputItemFunctionCallOutputOutputUnionParam{OfString: openai.Opt(msg.Content)},
			}})
		default:
			input = append(input, responses.ResponseInputItemUnionParam{OfMessage: &responses.EasyInputMessageParam{
				Role:    responses.EasyInputMessageRoleUser,
				Content: chatGPTMessageContent(msg),
			}})
		}
	}
	return input, instructions.String()
}

func translateChatGPTTools(tools []Tool) []responses.ToolUnionParam {
	result := make([]responses.ToolUnionParam, 0, len(tools))
	for _, tool := range tools {
		fn := responses.FunctionToolParam{
			Name: tool.Name, Parameters: normalizeChatGPTToolSchema(tool.Parameters), Strict: openai.Opt(false),
		}
		if tool.Description != "" {
			fn.Description = openai.Opt(tool.Description)
		}
		result = append(result, responses.ToolUnionParam{OfFunction: &fn})
	}
	return result
}

// The Responses API validates `required` as an array and `properties` as an
// object when either field is present. Some legacy tools provide typed nils,
// which otherwise become JSON null. Normalize only JSON Schema object nodes
// and leave the caller's schema untouched for other providers.
func normalizeChatGPTToolSchema(input map[string]interface{}) map[string]interface{} {
	if input == nil {
		return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}, "required": []interface{}{}}
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}, "required": []interface{}{}}
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(raw, &schema); err != nil || schema == nil {
		return map[string]interface{}{"type": "object", "properties": map[string]interface{}{}, "required": []interface{}{}}
	}
	if schema["type"] == nil {
		schema["type"] = "object"
	}
	normalizeChatGPTSchemaNode(schema)
	return schema
}

func normalizeChatGPTSchemaNode(value any) {
	switch node := value.(type) {
	case map[string]interface{}:
		if node["type"] == "object" {
			if node["properties"] == nil {
				node["properties"] = map[string]interface{}{}
			}
			if node["required"] == nil {
				node["required"] = []interface{}{}
			}
		}
		for _, child := range node {
			normalizeChatGPTSchemaNode(child)
		}
	case []interface{}:
		for _, child := range node {
			normalizeChatGPTSchemaNode(child)
		}
	}
}

func parseChatGPTResponse(resp *responses.Response) *ChatResponse {
	result := &ChatResponse{FinishReason: "stop"}
	var content strings.Builder
	for _, item := range resp.Output {
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				if part.Type == "output_text" {
					content.WriteString(part.Text)
				} else if part.Type == "refusal" {
					content.WriteString(part.Refusal)
				}
			}
		case "function_call":
			args := item.Arguments
			if !json.Valid([]byte(args)) {
				args = "{}"
			}
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: item.CallID, Name: item.Name, Arguments: args})
		}
	}
	result.Content = content.String()
	if len(result.ToolCalls) > 0 {
		result.FinishReason = "tool_calls"
	}
	result.PromptTokens = int(resp.Usage.InputTokens)
	result.CompletionTokens = int(resp.Usage.OutputTokens)
	result.TotalTokens = int(resp.Usage.TotalTokens)
	return result
}

func chatGPTMessageContent(msg Message) responses.EasyInputMessageContentUnionParam {
	if len(msg.Parts) == 0 {
		return responses.EasyInputMessageContentUnionParam{OfString: openai.Opt(msg.Content)}
	}
	var parts responses.ResponseInputMessageContentListParam
	if msg.Content != "" {
		parts = append(parts, responses.ResponseInputContentUnionParam{OfInputText: &responses.ResponseInputTextParam{Text: msg.Content}})
	}
	for _, p := range msg.Parts {
		switch p.Type {
		case "text":
			parts = append(parts, responses.ResponseInputContentUnionParam{OfInputText: &responses.ResponseInputTextParam{Text: p.Text}})
		case "image_base64", "image_url":
			url := p.ImageURL
			if p.Type == "image_base64" {
				url = "data:" + p.MimeType + ";base64," + p.ImageB64
			}
			parts = append(parts, responses.ResponseInputContentUnionParam{OfInputImage: &responses.ResponseInputImageParam{ImageURL: openai.Opt(url), Detail: "auto"}})
		}
	}
	return responses.EasyInputMessageContentUnionParam{OfInputItemContentList: parts}
}
