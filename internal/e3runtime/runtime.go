// Package e3runtime exposes the native Poly provider without loading the agent's
// tools, workspace, hooks or memory into an external customer's response.
package e3runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/costa/polypod/internal/chatgptauth"
	"github.com/costa/polypod/internal/provider"
)

const planScope = "chatgpt.tokens.use.direct"

var modelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._:/-]{0,127}$`)

type Status struct {
	Connected        bool   `json:"connected"`
	PlanPermission   bool   `json:"planPermission"`
	IdentityDigest   string `json:"identityDigest,omitempty"`
	ProviderVerified bool   `json:"providerVerified"`
}

func Connection(manager *chatgptauth.Manager) (Status, error) {
	cred, err := manager.Status()
	if err != nil {
		return Status{}, errors.New("Não foi possível ler a conexão nativa.")
	}
	if cred == nil {
		return Status{}, nil
	}
	s := Status{Connected: cred.AccessToken != "" && cred.Subject != "" && strings.HasPrefix(cred.ClientID, "oaiapp_")}
	for _, scope := range cred.Scopes {
		if scope == planScope {
			s.PlanPermission = s.Connected
		}
	}
	if s.Connected {
		h := sha256.Sum256([]byte(cred.Issuer + "\x00" + cred.ClientID + "\x00" + cred.Subject))
		s.IdentityDigest = hex.EncodeToString(h[:])
	}
	return s, nil
}

type Input struct {
	Model  string `json:"model"`
	Policy string `json:"policy"`
	Prompt string `json:"prompt"`
}

// Respond is deliberately a single model request: no tool executor is created.
// Unsolicited calls and incomplete responses fail rather than becoming actions.
func Respond(ctx context.Context, in Input, backend provider.Provider, out io.Writer) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !modelID.MatchString(in.Model) || strings.TrimSpace(in.Prompt) == "" || len(in.Prompt) > 1<<20 || len(in.Policy) > 64<<10 {
		return errors.New("Pedido nativo inválido.")
	}
	enc := json.NewEncoder(out)
	if err := enc.Encode(map[string]any{"type": "progress", "phase": "thinking", "toolCallsStarted": 0, "toolCallsCompleted": 0}); err != nil {
		return err
	}
	reply, err := backend.Chat(ctx, provider.ChatRequest{Model: in.Model, Messages: []provider.Message{
		{Role: "system", Content: in.Policy}, {Role: "user", Content: in.Prompt},
	}})
	if err != nil || reply == nil || ctx.Err() != nil {
		return errors.New("A execução nativa não concluiu; confira a conexão e a cota da conta.")
	}
	if len(reply.ToolCalls) != 0 || strings.TrimSpace(reply.Content) == "" || len(reply.Content) > 2<<20 {
		return errors.New("O provedor retornou uma resposta incompatível com o atendimento restrito.")
	}
	if reply.PromptTokens >= 0 && reply.CompletionTokens >= 0 && reply.CacheReadTokens >= 0 && reply.CacheReadTokens <= reply.PromptTokens && (reply.PromptTokens > 0 || reply.CompletionTokens > 0) {
		if err := enc.Encode(map[string]any{"type": "usage", "usage": map[string]any{
			"provider": "chatgpt", "inputTokens": reply.PromptTokens,
			"cachedInputTokens": reply.CacheReadTokens, "outputTokens": reply.CompletionTokens,
		}}); err != nil {
			return err
		}
	}
	return enc.Encode(map[string]any{"type": "done", "content": reply.Content})
}

// Run is the fixed `polypod e3` adapter. The connection remains in native Poly
// encrypted storage. Neither access tokens nor refresh tokens enter its JSON.
func Run(ctx context.Context, args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("Informe status, models, response ou maintain.")
	}
	if args[0] == "maintain" {
		return Maintain(ctx, args[1:], out)
	}
	if len(args) != 1 {
		return errors.New("Informe status, models ou response.")
	}
	manager := chatgptauth.NewManager(chatgptauth.DefaultCredentialPath())
	s, err := Connection(manager)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	if args[0] == "status" {
		return enc.Encode(s)
	}
	if !s.Connected || !s.PlanPermission {
		return errors.New("Conecte a conta ChatGPT e autorize o uso do plano.")
	}
	switch args[0] {
	case "preflight":
		if _, err := manager.AccessToken(ctx); err != nil {
			return errors.New("Reconecte a conta ChatGPT nativa da Poly.")
		}
		current, err := Connection(manager)
		if err != nil {
			return err
		}
		return enc.Encode(current)
	case "models":
		models, err := manager.Models(ctx)
		if err != nil {
			return errors.New("Não foi possível consultar os modelos da conta.")
		}
		ids := make([]string, 0, len(models))
		seen := map[string]bool{}
		for _, model := range models {
			id := model.Name()
			if modelID.MatchString(id) && !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
		return enc.Encode(map[string]any{"models": ids})
	case "response":
		var request Input
		dec := json.NewDecoder(io.LimitReader(in, (2<<20)+1))
		dec.DisallowUnknownFields()
		if dec.Decode(&request) != nil || dec.Decode(&struct{}{}) != io.EOF {
			return errors.New("Pedido nativo inválido.")
		}
		return Respond(ctx, request, provider.NewChatGPT(manager.AccessToken), out)
	}
	return errors.New("Comando nativo desconhecido.")
}
