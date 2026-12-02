package tool

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/costa/polypod/internal/evolution"
	"github.com/costa/polypod/internal/types"
)

func TestEvolutionToolReviewedApplyAndActivationRetry(t *testing.T) {
	dir := t.TempDir()
	store, err := evolution.Open(filepath.Join(dir, "state", "evolution.db"), filepath.Join(dir, ".polypod", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	activations := 0
	registry := NewRegistry()
	RegisterEvolutionTool(registry, store, func(name string) error {
		if name == "" {
			t.Fatal("activation received empty name")
		}
		activations++
		return nil
	})
	tool, ok := registry.Get("skill_evolution")
	if !ok || !tool.IsDestructive(map[string]any{"action": "apply"}) ||
		!tool.IsReadOnly(map[string]any{"action": "patterns"}) {
		t.Fatal("evolution tool classification is incorrect")
	}
	ctx := types.ToolContext{Context: context.Background()}
	if result, err := registry.Execute("skill_evolution", map[string]any{"action": "record"}, ctx); err != nil || !result.IsError {
		t.Fatalf("agent could assert its own outcome: %+v, %v", result, err)
	}
	for _, id := range []string{"run-1", "run-2", "run-3"} {
		if _, err := store.RecordOutcome(ctx.Context, evolution.OutcomeInput{
			SourceKind: "task", SourceID: id, PatternKey: "browse report",
			Success: true, VerifiedBy: "user-1", EvidenceRef: "task:" + id,
			ToolNames: []string{"browser_observe", "browser_act"},
		}); err != nil {
			t.Fatalf("trusted record %s: %v", id, err)
		}
	}
	result, err := registry.Execute("skill_evolution", map[string]any{"action": "propose", "pattern_key": "browse report"}, ctx)
	if err != nil || result.IsError {
		t.Fatalf("propose = %+v, %v", result, err)
	}
	var draft evolution.Draft
	if err := json.Unmarshal([]byte(result.Content), &draft); err != nil {
		t.Fatal(err)
	}
	result, err = registry.Execute("skill_evolution", map[string]any{"action": "apply", "draft_id": draft.ID}, ctx)
	if err != nil || !result.IsError || activations != 0 {
		t.Fatalf("apply without confirmation = %+v, %v, activations %d", result, err, activations)
	}
	result, err = registry.Execute("skill_evolution", map[string]any{
		"action": "review", "draft_id": draft.ID, "decision": "approve", "reviewer": "user-1",
	}, ctx)
	if err != nil || result.IsError {
		t.Fatalf("review = %+v, %v", result, err)
	}
	args := map[string]any{"action": "apply", "draft_id": draft.ID, "confirm": true}
	for range 2 {
		result, err = registry.Execute("skill_evolution", args, ctx)
		if err != nil || result.IsError {
			t.Fatalf("apply = %+v, %v", result, err)
		}
	}
	if activations != 2 {
		t.Fatalf("activation callback count = %d, want 2 for retry", activations)
	}
}

func TestEvolutionToolBlocksDestructiveActionsWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	store, err := evolution.Open(filepath.Join(dir, "state", "evolution.db"), filepath.Join(dir, ".polypod", "skills"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	registry := NewRegistry()
	RegisterEvolutionToolWithOptions(registry, store, nil, EvolutionToolOptions{AllowDestructive: false})
	ctx := types.ToolContext{Context: context.Background()}

	if res, err := registry.Execute("skill_evolution", map[string]any{"action": "patterns"}, ctx); err != nil || res.IsError {
		t.Fatalf("read-only patterns should still succeed: %+v %v", res, err)
	}
	if res, err := registry.Execute("skill_evolution", map[string]any{
		"action": "review", "draft_id": "d1", "decision": "approve", "reviewer": "u1",
	}, ctx); err != nil || !res.IsError {
		t.Fatalf("review must fail when AllowDestructive=false: %+v %v", res, err)
	}
	if res, err := registry.Execute("skill_evolution", map[string]any{
		"action": "apply", "draft_id": "d1", "confirm": true,
	}, ctx); err != nil || !res.IsError {
		t.Fatalf("apply must fail when AllowDestructive=false: %+v %v", res, err)
	}
}
