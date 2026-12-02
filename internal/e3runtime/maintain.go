package e3runtime

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/costa/polypod/internal/conversation"
	"github.com/costa/polypod/internal/database"
)

// Maintain prunes expired routine sessions from SQLite and truncates the WAL
// while preserving interactive sessions, memories, and the conversation_journal
// MAX(sequence) watermark.
func Maintain(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("maintain", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dbPath := fs.String("db", "/data/polypod.db", "SQLite database path")
	prefix := fs.String("prefix", "headless:rotina_", "session ID prefix to prune")
	retentionDays := fs.Int("retention-days", 14, "retention in days for matching sessions")
	if err := fs.Parse(args); err != nil {
		return errors.New("Parâmetros inválidos para manutenção.")
	}
	if strings.TrimSpace(*dbPath) == "" || *retentionDays < 1 || *retentionDays > 3650 {
		return errors.New("Parâmetros de retenção inválidos.")
	}
	if _, err := os.Stat(*dbPath); errors.Is(err, os.ErrNotExist) {
		return json.NewEncoder(out).Encode(conversation.PruneResult{})
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	sq, err := database.NewSQLite(*dbPath, logger)
	if err != nil {
		return err
	}
	defer sq.Close()

	cutoff := time.Now().UTC().Add(-time.Duration(*retentionDays) * 24 * time.Hour)
	res, err := conversation.PruneSQLiteSessions(ctx, sq.DB, *prefix, cutoff, nil)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(res)
}
