package conversation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PruneResult summarizes expired sessions and journal entries deleted during maintenance.
type PruneResult struct {
	SessionsDeleted int64 `json:"sessionsDeleted"`
	JournalDeleted  int64 `json:"journalDeleted"`
	WALCheckpointed bool  `json:"walCheckpointed"`
}

// PruneSessions deletes expired SQLite sessions matching idPrefix (e.g.
// "headless:rotina_") and their corresponding conversation_journal rows while
// strictly preserving the journal's MAX(sequence) watermark so consolidation
// cursors (dream/episode) never regress. Interactive sessions and memories are
// never modified.
func (s *Store) PruneSessions(ctx context.Context, idPrefix string, olderThan time.Time) (PruneResult, error) {
	if s.sqliteDB == nil {
		return PruneResult{}, nil
	}
	idPrefix = strings.TrimSpace(idPrefix)
	if len(idPrefix) < 4 || strings.ContainsAny(idPrefix, "%_") && !strings.HasPrefix(idPrefix, "headless:") {
		return PruneResult{}, errors.New("prune: idPrefix inválido")
	}
	return PruneSQLiteSessions(ctx, s.sqliteDB, idPrefix, olderThan, func(deleted []string) {
		s.mu.Lock()
		for _, id := range deleted {
			delete(s.sessions, id)
		}
		s.mu.Unlock()
	})
}

// PruneSQLiteSessions performs prefix-scoped TTL pruning directly on a SQLite
// handle and truncates the WAL file. It escapes SQL LIKE wildcards in idPrefix.
func PruneSQLiteSessions(ctx context.Context, db *sql.DB, idPrefix string, olderThan time.Time, onDeleted func([]string)) (PruneResult, error) {
	if db == nil {
		return PruneResult{}, errors.New("prune: sqlite db ausente")
	}
	idPrefix = strings.TrimSpace(idPrefix)
	if len(idPrefix) < 4 {
		return PruneResult{}, errors.New("prune: idPrefix curto demais")
	}
	escaped := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(idPrefix) + "%"
	cutoff := olderThan.UTC()

	rows, err := db.QueryContext(ctx,
		`SELECT id, updated_at FROM sessions WHERE id LIKE ? ESCAPE '\'`, escaped)
	if err != nil {
		return PruneResult{}, fmt.Errorf("prune: listando sessões: %w", err)
	}
	var expired []string
	for rows.Next() {
		var id, rawUpdated string
		if err := rows.Scan(&id, &rawUpdated); err != nil {
			rows.Close()
			return PruneResult{}, fmt.Errorf("prune: lendo sessão: %w", err)
		}
		ts, ok := parseSQLiteSessionTime(rawUpdated)
		if ok && ts.Before(cutoff) {
			expired = append(expired, id)
		}
	}
	if err := rows.Close(); err != nil {
		return PruneResult{}, fmt.Errorf("prune: fechando consulta de sessões: %w", err)
	}

	var result PruneResult
	if len(expired) > 0 {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return PruneResult{}, fmt.Errorf("prune: iniciando transação: %w", err)
		}
		defer tx.Rollback()

		hasJournal, err := sqliteTableExists(ctx, tx, "conversation_journal")
		if err != nil {
			return PruneResult{}, err
		}
		for _, sid := range expired {
			if hasJournal {
				res, err := tx.ExecContext(ctx,
					`DELETE FROM conversation_journal
					  WHERE json_extract(entry, '$.session_id') = ?
					    AND sequence < (SELECT COALESCE(MAX(sequence), 0) FROM conversation_journal)`, sid)
				if err != nil {
					return PruneResult{}, fmt.Errorf("prune: removendo journal da sessão %s: %w", sid, err)
				}
				if n, _ := res.RowsAffected(); n > 0 {
					result.JournalDeleted += n
				}
			}
			res, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sid)
			if err != nil {
				return PruneResult{}, fmt.Errorf("prune: removendo sessão %s: %w", sid, err)
			}
			if n, _ := res.RowsAffected(); n > 0 {
				result.SessionsDeleted += n
			}
		}
		if err := tx.Commit(); err != nil {
			return PruneResult{}, fmt.Errorf("prune: confirmando transação: %w", err)
		}
		if onDeleted != nil {
			onDeleted(expired)
		}
	}

	if _, err := db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		return result, fmt.Errorf("prune: wal_checkpoint: %w", err)
	}
	result.WALCheckpointed = true
	return result, nil
}

func sqliteTableExists(ctx context.Context, tx *sql.Tx, name string) (bool, error) {
	var found string
	err := tx.QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("prune: verificando tabela %s: %w", name, err)
	}
	return found == name, nil
}

func parseSQLiteSessionTime(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	// Strip Go monotonic suffix " m=+..." if present.
	if idx := strings.Index(s, " m="); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	layouts := []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999 -0700 MST",
		"2006-01-02 15:04:05.999999999 +0000 UTC",
		"2006-01-02 15:04:05 -0700 MST",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
