package conversation

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/costa/polypod/internal/database"
)

func TestPruneSQLiteSessionsPreservesInteractiveMemoriesAndMaxSequence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "polypod.db")
	sq, err := database.NewSQLite(dbPath, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer sq.Close()
	if err := sq.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	store := NewStore(nil, sq.DB, "")

	// Seed interactive session, recent routine session, and two expired routine sessions
	// where the highest journal sequence belongs to an expired routine session.
	saveTurn := func(userID, content string) {
		sess, err := store.Get(ctx, "headless", userID)
		if err != nil {
			t.Fatal(err)
		}
		jCtx := WithJournalScope(ctx, "headless", userID, "headless:"+userID, "default")
		sess.Messages = append(sess.Messages, Message{Role: RoleUser, Content: content, Timestamp: time.Now().UTC()})
		if err := store.Save(jCtx, sess); err != nil {
			t.Fatal(err)
		}
	}
	saveTurn("interactive123", "conversa interativa")
	saveTurn("rotina_recent1", "rotina recente")
	saveTurn("rotina_old1", "rotina antiga 1")
	saveTurn("rotina_old2", "rotina antiga 2 com maior sequence")

	if _, err := sq.DB.ExecContext(ctx, `INSERT INTO memories(topic, content) VALUES('keep_me', 'valor preservado')`); err != nil {
		t.Fatal(err)
	}

	oldStamp := time.Now().UTC().Add(-20 * 24 * time.Hour).Format("2006-01-02 15:04:05.999999999 +0000 UTC") + " m=+1.0"
	for _, sid := range []string{"headless:rotina_old1", "headless:rotina_old2"} {
		if _, err := sq.DB.ExecContext(ctx, `UPDATE sessions SET updated_at = ? WHERE id = ?`, oldStamp, sid); err != nil {
			t.Fatal(err)
		}
	}

	var maxBefore int64
	if err := sq.DB.QueryRowContext(ctx, `SELECT MAX(sequence) FROM conversation_journal`).Scan(&maxBefore); err != nil {
		t.Fatal(err)
	}

	res, err := store.PruneSessions(ctx, "headless:rotina_", time.Now().UTC().Add(-14*24*time.Hour))
	if err != nil {
		t.Fatalf("PruneSessions failed: %v", err)
	}
	if res.SessionsDeleted != 2 || res.JournalDeleted != 1 || !res.WALCheckpointed {
		t.Fatalf("unexpected prune result: %+v", res)
	}

	var maxAfter int64
	if err := sq.DB.QueryRowContext(ctx, `SELECT MAX(sequence) FROM conversation_journal`).Scan(&maxAfter); err != nil {
		t.Fatal(err)
	}
	if maxAfter != maxBefore {
		t.Fatalf("MAX(sequence) regressed: before=%d after=%d", maxBefore, maxAfter)
	}

	var remainingSessions int
	if err := sq.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sessions`).Scan(&remainingSessions); err != nil {
		t.Fatal(err)
	}
	if remainingSessions != 2 {
		t.Fatalf("remaining sessions = %d, want 2 (interactive + recent routine)", remainingSessions)
	}

	var memCount int
	if err := sq.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE topic='keep_me'`).Scan(&memCount); err != nil {
		t.Fatal(err)
	}
	if memCount != 1 {
		t.Fatalf("memories altered: count=%d", memCount)
	}
}
