package automemory

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/costa/polypod/internal/conversation"
	"github.com/costa/polypod/internal/database"
	"github.com/costa/polypod/internal/memory"
)

func TestDreamAndEpisodeSkipRoutinePrefixAndUseOwnerScope(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	sq, err := database.NewSQLite(filepath.Join(dir, "polypod.db"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer sq.Close()
	if err := sq.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	convStore := conversation.NewStore(nil, sq.DB, "")
	memStore := memory.NewManagedStore(memory.NewSQLiteStore(sq.DB))

	// 1. Save a routine turn that must be ignored by both EpisodeService and DreamService.
	rotSess, err := convStore.Get(ctx, "headless", "rotina_abc123")
	if err != nil {
		t.Fatal(err)
	}
	rotCtx := conversation.WithJournalScope(ctx, "headless", "rotina_abc123", "headless:rotina_abc123", "default")
	rotSess.Messages = append(rotSess.Messages,
		conversation.Message{Role: conversation.RoleUser, Content: "Execute a varredura de rotina operacional completa da E3 agora.", Timestamp: time.Now().UTC()},
		conversation.Message{Role: conversation.RoleAssistant, Content: "Rotina executada com sucesso.", Timestamp: time.Now().UTC()},
	)
	if err := convStore.Save(rotCtx, rotSess); err != nil {
		t.Fatal(err)
	}

	// 2. Save an interactive admin turn with OwnerScope.
	ownerScope := "owner:operator12345678"
	admSess, err := convStore.Get(ctx, "headless", "conv_admin_1")
	if err != nil {
		t.Fatal(err)
	}
	admCtx := conversation.WithJournalScope(ctx, "headless", "conv_admin_1", "headless:conv_admin_1", "default")
	admCtx = conversation.WithJournalOwnerScope(admCtx, ownerScope)
	userText := "Configure os resumos executivos para sempre destacar prazos fatais primeiro."
	admSess.Messages = append(admSess.Messages,
		conversation.Message{Role: conversation.RoleUser, Content: userText, Timestamp: time.Now().UTC()},
		conversation.Message{Role: conversation.RoleAssistant, Content: "Combinado, vou destacar prazos fatais primeiro.", Timestamp: time.Now().UTC()},
	)
	if err := convStore.Save(admCtx, admSess); err != nil {
		t.Fatal(err)
	}

	epSvc := NewEpisodeService(EpisodeConfig{
		Logger:              slog.Default(),
		SessionStore:        convStore,
		Memory:              memStore,
		StateFile:           filepath.Join(dir, "episode-state.json"),
		SkipSessionPrefixes: []string{"headless:rotina_"},
	})
	if err := epSvc.RunNow(ctx); err != nil {
		t.Fatalf("EpisodeService.RunNow: %v", err)
	}
	if epSvc.Stats().EpisodesSaved != 1 {
		t.Fatalf("expected exactly 1 episode (routine skipped), got %+v", epSvc.Stats())
	}

	extractCalls := 0
	var capturedMsgID string
	dreamSvc := NewDreamService(DreamConfig{
		Logger:              slog.Default(),
		SessionStore:        convStore,
		Memory:              memStore,
		StateFile:           filepath.Join(dir, "dream-state.json"),
		SkipSessionPrefixes: []string{"headless:rotina_"},
		ExtractFn: func(ctx context.Context, transcript string) ([]ExtractedMemory, error) {
			extractCalls++
			// Extract the message ID from "[headless:conv_admin_1 message=<id>]"
			if idx := len("[headless:conv_admin_1 message="); len(transcript) > idx {
				rest := transcript[idx:]
				for i := 0; i < len(rest); i++ {
					if rest[i] == ']' {
						capturedMsgID = rest[:i]
						break
					}
				}
			}
			return []ExtractedMemory{{
				FactKey:    "formato_resumo_executivo",
				Type:       "preference",
				Content:    "Resumos executivos devem destacar prazos fatais primeiro.",
				Importance: 4,
				Evidence:   []MemoryEvidence{{MessageID: capturedMsgID, Quote: "sempre destacar prazos fatais primeiro"}},
			}}, nil
		},
	})
	if err := dreamSvc.RunNow(ctx); err != nil {
		t.Fatalf("DreamService.RunNow: %v", err)
	}
	if extractCalls != 1 || dreamSvc.Stats().MemoriesAdded != 1 {
		t.Fatalf("expected 1 extraction and 1 saved dream memory, calls=%d stats=%+v", extractCalls, dreamSvc.Stats())
	}

	// Verify the operator sees the dream memory from a DIFFERENT conversation, while another operator does not.
	otherChatSameOwner := memory.WithOwnerScope(memory.WithSessionScope(ctx, "headless:conv_admin_2"), ownerScope)
	found, err := memStore.List(otherChatSameOwner)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].SessionID != ownerScope {
		t.Fatalf("owner should see dream memory in new chat: %+v", found)
	}
	otherOwner := memory.WithOwnerScope(memory.WithSessionScope(ctx, "headless:conv_other"), "owner:other99999999999")
	foundOther, err := memStore.List(otherOwner)
	if err != nil {
		t.Fatal(err)
	}
	if len(foundOther) != 0 {
		t.Fatalf("other owner must see 0 memories, got %+v", foundOther)
	}
}
