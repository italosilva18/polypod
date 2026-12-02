package memory

import (
	"context"
	"testing"
)

func TestOwnerScopeSharesOnlySameOperatorFactsAndBlocksEpisodesAndOthers(t *testing.T) {
	ownerA := "owner:aaaaaaaa11111111"
	ownerB := "owner:bbbbbbbb22222222"

	ctxA := WithOwnerScope(WithSessionScope(context.Background(), "headless:convA2"), ownerA)
	ctxB := WithOwnerScope(WithSessionScope(context.Background(), "headless:convB1"), ownerB)
	ctxRoutine := WithSessionScope(context.Background(), "headless:rotina_123456")

	explicitA := Memory{Topic: "pref_relatorio", Content: "usar tabela", SessionID: ownerA, Source: "user"}
	dreamVerifiedA := Memory{Topic: "dream_fact_1", Content: "prefere resumo curto", SessionID: ownerA, Source: "dream", Tags: []string{"evidence:quote_verified"}}
	dreamUnverifiedA := Memory{Topic: "dream_fact_2", Content: "sem citacao", SessionID: ownerA, Source: "dream"}
	episodeA := Memory{Topic: "episode_1", Content: "historico", SessionID: ownerA, Source: "dream_episode"}

	if !memoryVisible(ctxA, explicitA) {
		t.Fatal("owner A should see own explicit memory across chats")
	}
	if !memoryVisible(ctxA, dreamVerifiedA) {
		t.Fatal("owner A should see own quote-verified dream memory across chats")
	}
	if memoryVisible(ctxA, dreamUnverifiedA) {
		t.Fatal("unverified dream memory must not cross conversations")
	}
	if memoryVisible(ctxA, episodeA) {
		t.Fatal("dream_episode must not cross conversations via owner scope")
	}
	if memoryVisible(ctxB, explicitA) || memoryVisible(ctxB, dreamVerifiedA) {
		t.Fatal("owner B must never see owner A memories")
	}
	if memoryVisible(ctxRoutine, explicitA) || memoryVisible(ctxRoutine, dreamVerifiedA) {
		t.Fatal("routine session without owner scope must never see operator memories")
	}
}
