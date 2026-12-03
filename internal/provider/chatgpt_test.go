package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTranslateChatGPTMessagesUsesInstructionsAndFunctionOutputs(t *testing.T) {
	input, instructions := translateChatGPTMessages([]Message{
		{Role: "system", Content: "system rules"},
		{Role: "user", Content: "do it"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_1", Name: "shell", Arguments: `{"command":"pwd"}`}}},
		{Role: "tool", ToolCallID: "call_1", Content: "/tmp"},
	})
	if instructions != "system rules" {
		t.Fatalf("instructions = %q", instructions)
	}
	if len(input) != 3 {
		t.Fatalf("input items = %d, esperado 3", len(input))
	}
	if input[1].OfFunctionCall == nil || input[1].OfFunctionCall.Name != "shell" {
		t.Fatal("function call nao foi traduzida")
	}
	if input[2].OfFunctionCallOutput == nil || input[2].OfFunctionCallOutput.CallID != "call_1" {
		t.Fatal("function output nao foi traduzido")
	}
}

func TestTranslateChatGPTTools(t *testing.T) {
	tools := translateChatGPTTools([]Tool{{
		Name: "computer", Description: "operate locally",
		Parameters: map[string]interface{}{"type": "object"},
	}})
	if len(tools) != 1 || tools[0].OfFunction == nil || tools[0].OfFunction.Name != "computer" {
		t.Fatal("tool local nao foi traduzida para Responses API")
	}
}

func TestTranslateChatGPTToolsSerializesValidObjectSchemas(t *testing.T) {
	legacy := map[string]interface{}{
		"type": "object", "properties": map[string]interface{}(nil), "required": []string(nil),
	}
	nested := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"options": map[string]interface{}{"type": "object", "required": []string(nil), "properties": map[string]interface{}(nil)},
		},
		"required": []string{"options"},
		"$defs":    map[string]interface{}{"identifier": map[string]interface{}{"type": "string"}},
	}
	encoded, err := json.Marshal(translateChatGPTTools([]Tool{
		{Name: "no_args", Parameters: legacy},
		{Name: "with_options", Parameters: nested},
	}))
	if err != nil {
		t.Fatal(err)
	}
	var wire []map[string]interface{}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatal(err)
	}
	if len(wire) != 2 {
		t.Fatalf("wire tools = %d", len(wire))
	}
	params := wire[0]["parameters"].(map[string]interface{})
	if _, ok := params["properties"].(map[string]interface{}); !ok {
		t.Fatalf("no-arg properties is not an object: %s", encoded)
	}
	if required, ok := params["required"].([]interface{}); !ok || len(required) != 0 {
		t.Fatalf("no-arg required is not an empty array: %s", encoded)
	}
	params = wire[1]["parameters"].(map[string]interface{})
	options := params["properties"].(map[string]interface{})["options"].(map[string]interface{})
	if required, ok := options["required"].([]interface{}); !ok || len(required) != 0 {
		t.Fatalf("nested required is not an empty array: %s", encoded)
	}
	if _, ok := params["$defs"].(map[string]interface{}); !ok {
		t.Fatalf("$defs was lost: %s", encoded)
	}
	if required, ok := legacy["required"].([]string); !ok || required != nil {
		t.Fatal("normalization mutated original schema")
	}
}

func TestChatGPTImageWirePayload(t *testing.T) {
	input, _ := translateChatGPTMessages([]Message{{Role: "user", Content: "screen", Parts: []ContentPart{{Type: "image_base64", MimeType: "image/png", ImageB64: "cG5n"}}}})
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"type":"input_image"`) || !strings.Contains(string(data), "data:image/png;base64,cG5n") || !strings.Contains(string(data), "screen") {
		t.Fatalf("image not serialized: %s", data)
	}
}

func TestChatGPTRetriesTransientStreamEOFBeforeEmission(t *testing.T) {
	attempts := 0
	p := &ChatGPT{
		retryBackoff: time.Millisecond,
		streamOnceFn: func(ctx context.Context, req ChatRequest, cb StreamCallback, itemReady func(int64, *ToolCall)) (*ChatResponse, error) {
			attempts++
			if itemReady != nil {
				// Non-function placeholder must not block transient retry.
				itemReady(0, nil)
			}
			if attempts < 3 {
				return nil, io.ErrUnexpectedEOF
			}
			return &ChatResponse{Content: "ok"}, nil
		},
	}
	resp, err := p.ChatStreamWithCompletedCalls(context.Background(), ChatRequest{Model: "gpt-6.1-sol"}, func(StreamDelta) {}, func(int64, *ToolCall) {})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.Content != "ok" || attempts != 3 {
		t.Fatalf("resp=%+v attempts=%d", resp, attempts)
	}
}

func TestChatGPTDoesNotRetryAfterToolOrTextEmissionOrClientError(t *testing.T) {
	attempts := 0
	p := &ChatGPT{
		retryBackoff: time.Millisecond,
		streamOnceFn: func(ctx context.Context, req ChatRequest, cb StreamCallback, itemReady func(int64, *ToolCall)) (*ChatResponse, error) {
			attempts++
			if itemReady != nil {
				itemReady(0, &ToolCall{ID: "call_1", Name: "bash", Arguments: "{}"})
			}
			return nil, io.ErrUnexpectedEOF
		},
	}
	if _, err := p.ChatStreamWithCompletedCalls(context.Background(), ChatRequest{Model: "gpt-6.1-sol"}, func(StreamDelta) {}, func(int64, *ToolCall) {}); err == nil {
		t.Fatal("expected error after tool emission")
	}
	if attempts != 1 {
		t.Fatalf("retried after tool dispatch: attempts=%d", attempts)
	}

	attempts = 0
	p2 := &ChatGPT{
		retryBackoff: time.Millisecond,
		streamOnceFn: func(ctx context.Context, req ChatRequest, cb StreamCallback, itemReady func(int64, *ToolCall)) (*ChatResponse, error) {
			attempts++
			return nil, errors.New("400 invalid_request")
		},
	}
	if _, err := p2.ChatStream(context.Background(), ChatRequest{Model: "gpt-6.1-sol"}, nil); err == nil {
		t.Fatal("expected 400 error")
	}
	if attempts != 1 {
		t.Fatalf("retried on 400 client error: attempts=%d", attempts)
	}
}

func TestSSESanitizingReaderDropsKeepAlivesAndEmptyEvents(t *testing.T) {
	raw := strings.Join([]string{
		"",
		": keep-alive",
		"",
		": ping\r",
		"\r",
		"event: ping",
		"",
		"data:",
		"",
		"data:   ",
		"",
		"event: response.output_text.delta",
		": interleaved comment",
		`data: {"type":"response.output_text.delta","delta":"ok"}`,
		"",
		"data: [DONE]",
		"",
		`data: {"type":"trailing"}`,
	}, "\n")

	r := newSSESanitizingReader(io.NopCloser(strings.NewReader(raw)))
	gotBytes, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("ReadAll error: %v", err)
	}
	got := string(gotBytes)
	want := "event: response.output_text.delta\n" +
		`data: {"type":"response.output_text.delta","delta":"ok"}` + "\n\n" +
		"data: [DONE]\n\n" +
		`data: {"type":"trailing"}` + "\n\n"
	if got != want {
		t.Fatalf("sanitized SSE mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestChatGPTStreamSurvivesSSEKeepAliveCommentsEndToEnd(t *testing.T) {
	ssePayload := "" +
		": keep-alive\n\n" +
		"\r\n\r\n" +
		"event: ping\n\n" +
		"data:   \n\n" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Ola \"}\n\n" +
		": keep-alive mid-stream\n\n" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"E3\"}\n\n" +
		": keep-alive before completed\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Ola E3\"}]}],\"usage\":{\"input_tokens\":10,\"output_tokens\":5,\"total_tokens\":15}}}\n\n" +
		"data: [DONE]\n\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ssePayload)
	}))
	defer srv.Close()

	p := &ChatGPT{
		tokenSource: func(context.Context) (string, error) { return "test-token", nil },
		baseURL:     srv.URL,
		httpClient:  srv.Client(),
	}

	var deltas []string
	resp, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "gpt-6.1-sol",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, func(d StreamDelta) {
		if d.Content != "" {
			deltas = append(deltas, d.Content)
		}
	})
	if err != nil {
		t.Fatalf("ChatStream failed on SSE with keep-alive comments: %v", err)
	}
	if resp.Content != "Ola E3" {
		t.Fatalf("content = %q, want %q", resp.Content, "Ola E3")
	}
	if strings.Join(deltas, "") != "Ola E3" {
		t.Fatalf("deltas = %v, want Ola E3", deltas)
	}
	if resp.TotalTokens != 15 {
		t.Fatalf("totalTokens = %d, want 15", resp.TotalTokens)
	}
}

func TestChatGPTRetriesUnexpectedEndOfJSONInputBeforeEmission(t *testing.T) {
	attempts := 0
	p := &ChatGPT{
		retryBackoff: time.Millisecond,
		streamOnceFn: func(ctx context.Context, req ChatRequest, cb StreamCallback, itemReady func(int64, *ToolCall)) (*ChatResponse, error) {
			attempts++
			if attempts < 4 {
				return nil, fmt.Errorf("ChatGPT Responses stream: unexpected end of JSON input")
			}
			return &ChatResponse{Content: "recovered"}, nil
		},
	}
	resp, err := p.ChatStream(context.Background(), ChatRequest{Model: "gpt-6.1-sol"}, nil)
	if err != nil {
		t.Fatalf("expected retry recovery, got error: %v", err)
	}
	if resp.Content != "recovered" || attempts != 4 {
		t.Fatalf("resp=%+v attempts=%d", resp, attempts)
	}
}

func TestChatGPTStreamSurvivesEmptyContentTypeWithKeepAlivesAndNonJSONPing(t *testing.T) {
	// Matches live api.openai.com/v1/responses behavior for gpt-6.1-sol OAuth
	// where HTTP 200 SSE responses omit the Content-Type header entirely ("").
	ssePayload := "\xef\xbb\xbf" +
		": keep-alive\n\n" +
		"\n\n" +
		"event: ping\ndata: keep-alive\n\n" +
		"event: response.output_text.delta\n" +
		"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Ok \"}\n\n" +
		": keep-alive\n\n" +
		"event: response.completed\n" +
		"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ct_empty\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Ok sem CT\"}]}],\"usage\":{\"input_tokens\":8,\"output_tokens\":4,\"total_tokens\":12}}}\n\n"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Explicitly prevent Go net/http from sniffing/setting Content-Type.
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, ssePayload)
	}))
	defer srv.Close()

	p := &ChatGPT{
		tokenSource: func(context.Context) (string, error) { return "test-token", nil },
		baseURL:     srv.URL,
		httpClient:  srv.Client(),
	}

	resp, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "gpt-6.1-sol",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream failed with empty Content-Type: %v", err)
	}
	if resp.Content != "Ok sem CT" || resp.TotalTokens != 12 {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestChatGPTStreamRetriesTruncatedJSONAtEOFAndRecovers(t *testing.T) {
	attempts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.Header()["Content-Type"] = nil
		w.WriteHeader(http.StatusOK)
		if attempts == 1 {
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"r1\"}}\n\nevent: response.output_item.added\ndata: {\"type\":\"response.output_item")
			return
		}
		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Recuperado\"}]}]}}\n\n")
	}))
	defer srv.Close()

	p := &ChatGPT{
		tokenSource:  func(context.Context) (string, error) { return "test-token", nil },
		baseURL:      srv.URL,
		httpClient:   srv.Client(),
		retryBackoff: time.Millisecond,
	}

	resp, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "gpt-6.1-sol",
		Messages: []Message{{Role: "user", Content: "ping"}},
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream did not recover from truncated EOF JSON: %v", err)
	}
	if resp.Content != "Recuperado" || attempts != 2 {
		t.Fatalf("resp=%+v attempts=%d", resp, attempts)
	}
}

func TestShouldSanitizeSSEResponse(t *testing.T) {
	cases := []struct {
		code int
		ct   string
		want bool
	}{
		{200, "", true},
		{200, "text/event-stream", true},
		{200, "text/event-stream; charset=utf-8", true},
		{200, "application/json", false},
		{400, "", false},
		{500, "text/event-stream", false},
	}
	for _, tc := range cases {
		resp := &http.Response{
			StatusCode: tc.code,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("")),
		}
		if tc.ct != "" {
			resp.Header.Set("Content-Type", tc.ct)
		}
		if got := shouldSanitizeSSEResponse(resp); got != tc.want {
			t.Fatalf("code=%d ct=%q: got %v want %v", tc.code, tc.ct, got, tc.want)
		}
	}
}
