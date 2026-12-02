package e3runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/costa/polypod/internal/chatgptauth"
	"github.com/costa/polypod/internal/provider"
)

type fakeProvider struct {
	call func(context.Context, provider.ChatRequest) (*provider.ChatResponse, error)
}

func (f fakeProvider) Name() string                   { return "chatgpt" }
func (f fakeProvider) SupportsVision() bool           { return true }
func (f fakeProvider) SupportsTools() bool            { return true }
func (f fakeProvider) SupportsStructuredOutput() bool { return false }
func (f fakeProvider) Chat(ctx context.Context, r provider.ChatRequest) (*provider.ChatResponse, error) {
	return f.call(ctx, r)
}
func (f fakeProvider) ChatStream(ctx context.Context, r provider.ChatRequest, _ provider.StreamCallback) (*provider.ChatResponse, error) {
	return f.Chat(ctx, r)
}

func TestRestrictedNativeResponseHasOnlyAuthorizedMessagesAndNoTools(t *testing.T) {
	var out bytes.Buffer
	err := Respond(context.Background(), Input{Model: "model-native", Policy: "política do perfil", Prompt: "contexto autorizado"}, fakeProvider{call: func(_ context.Context, r provider.ChatRequest) (*provider.ChatResponse, error) {
		if len(r.Tools) != 0 || len(r.Messages) != 2 || r.Messages[0].Role != "system" || r.Messages[0].Content != "política do perfil" || r.Messages[1].Content != "contexto autorizado" {
			t.Fatal("unexpected native input")
		}
		return &provider.ChatResponse{Content: "Resposta", PromptTokens: 9, CacheReadTokens: 2, CompletionTokens: 3}, nil
	}}, &out)
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	dec := json.NewDecoder(&out)
	for dec.More() {
		var e map[string]any
		if err := dec.Decode(&e); err != nil {
			t.Fatal(err)
		}
		events = append(events, e)
	}
	if len(events) != 3 || events[2]["type"] != "done" || events[2]["content"] != "Resposta" {
		t.Fatal(events)
	}
	u := events[1]["usage"].(map[string]any)
	if u["provider"] != "chatgpt" || u["inputTokens"] != float64(9) || u["cachedInputTokens"] != float64(2) {
		t.Fatal(u)
	}
}

func TestRestrictedNativeRejectsToolsIncompleteAndPrivateErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply *provider.ChatResponse
		err   error
	}{
		{"tool", &provider.ChatResponse{Content: "não publicar", ToolCalls: []provider.ToolCall{{Name: "shell", Arguments: `{"secret":"private"}`}}}, nil},
		{"empty", &provider.ChatResponse{}, nil}, {"nil", nil, nil}, {"provider", nil, errors.New("private-access-token")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := Respond(context.Background(), Input{Model: "model", Prompt: "sintético"}, fakeProvider{call: func(context.Context, provider.ChatRequest) (*provider.ChatResponse, error) { return tc.reply, tc.err }}, &out)
			if err == nil || strings.Contains(out.String(), `"type":"done"`) || strings.Contains(out.String(), "private") || strings.Contains(err.Error(), "private") {
				t.Fatal("unsafe terminal response")
			}
		})
	}
}

func TestRestrictedCancellationAndInvalidInputNeverInvokeProvider(t *testing.T) {
	called := false
	p := fakeProvider{call: func(context.Context, provider.ChatRequest) (*provider.ChatResponse, error) {
		called = true
		return nil, nil
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		ctx context.Context
		in  Input
	}{{ctx, Input{Model: "model", Prompt: "x"}}, {context.Background(), Input{Model: "model\nsecret", Prompt: "x"}}, {context.Background(), Input{Model: "model"}}} {
		if Respond(c.ctx, c.in, p, &bytes.Buffer{}) == nil {
			t.Fatal("request accepted")
		}
	}
	if called {
		t.Fatal("provider invoked despite rejected input")
	}
}

func TestNativeConnectionAndStatusNeverExposeCredentialsOrIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "account.enc")
	t.Setenv("POLYPOD_CHATGPT_AUTH_FILE", path)
	manager := chatgptauth.NewManager(path)
	if s, err := Connection(manager); err != nil || s.Connected {
		t.Fatal("missing account")
	}
	cred := &chatgptauth.Credential{Email: "private@example.test", Issuer: "https://auth.openai.com", Subject: "private-subject", ClientID: "oaiapp_fixture", AccessToken: "private-access", RefreshToken: "private-refresh", IDToken: "private-id-token", Scopes: []string{planScope}, ExpiresAt: time.Now().Add(time.Hour)}
	if err := chatgptauth.NewStore(path).Save(cred); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Run(context.Background(), []string{"status"}, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	var s Status
	if json.Unmarshal(out.Bytes(), &s) != nil || !s.Connected || !s.PlanPermission || len(s.IdentityDigest) != 64 || s.ProviderVerified {
		t.Fatal("status lost its evidence boundaries")
	}
	if strings.Contains(out.String(), "private") {
		t.Fatal("credential or raw identity exposed")
	}
	cred.Scopes = nil
	if err := chatgptauth.NewStore(path).Save(cred); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if Run(context.Background(), []string{"response"}, strings.NewReader(`{"model":"model","prompt":"test"}`), &out) == nil || out.Len() != 0 {
		t.Fatal("inference without plan consent")
	}
}
