package ai

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/costa/polypod/internal/config"
	providerapi "github.com/costa/polypod/internal/provider"
)

func TestPrimaryAnthropicUsesNativeStreamingAPI(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "e3-fake-key" {
			t.Errorf("wrong native endpoint or auth: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `event: message_start
data: {"type":"message_start","message":{"id":"msg-test","type":"message","role":"assistant","model":"claude-test","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}

event: content_block_start
data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}

event: content_block_delta
data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"resposta nativa"}}

event: content_block_stop
data: {"type":"content_block_stop","index":0}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}

event: message_stop
data: {"type":"message_stop"}

`)
	}))
	defer server.Close()
	client := NewClient(config.AIConfig{Provider: "anthropic", APIKey: "e3-fake-key", BaseURL: server.URL, Model: "claude-test"}, nil)
	var delta string
	response, err := client.CompleteWithToolsStream(context.Background(), []ChatMessage{{Role: "user", Content: "oi"}}, func(s string) { delta += s }, silentLogger())
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || response.Content != "resposta nativa" || delta != "resposta nativa" {
		t.Fatalf("native response=%+v delta=%q calls=%d", response, delta, calls)
	}
}

func TestNamedProviderDefaultsUseProviderFactory(t *testing.T) {
	client := NewClient(config.AIConfig{Provider: "xai", APIKey: "e3-fake-key", Model: "test"}, nil)
	compat, ok := client.responseProvider.(*providerapi.OpenAICompat)
	if !ok || compat.Name() != "xai" {
		t.Fatalf("expected xai provider, got %T", client.responseProvider)
	}
}
