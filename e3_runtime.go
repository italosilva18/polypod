package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/costa/polypod/internal/adapter"
	"github.com/costa/polypod/internal/taskqueue"
)

func headlessMemoryOwner(channel, userID string) string {
	if channel != "headless" || strings.HasPrefix(userID, "rotina_") {
		return ""
	}
	owner := strings.TrimSpace(os.Getenv("POLYPOD_MEMORY_OWNER"))
	if !strings.HasPrefix(owner, "owner:") || len(owner) < 14 || len(owner) > 128 {
		return ""
	}
	return owner
}

func isSkippedHeadlessRoutine(headlessPrompt string, prefixes []string) bool {
	if headlessPrompt == "" {
		return false
	}
	sessionID := "headless:" + strings.TrimSpace(os.Getenv("POLYPOD_HEADLESS_SESSION"))
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(sessionID, p) {
			return true
		}
	}
	return false
}

// Out-of-band memory consolidation (episode + dream) is strictly tool-free and
// runs without request-scoped API credentials; skip MCP auto-start to avoid
// spurious dial failures and skill warnings every maintenance window.
func shouldSkipMCPAutoStart(consolidateEnv string) bool {
	return strings.TrimSpace(consolidateEnv) == "1"
}

// The E3 gateway owns durable jobs and credentials per execution. Its ephemeral
// CLI must not open, recover or run a second queue from the shared data volume.
func openTaskQueueForRuntime(dataDir string) (*taskqueue.Queue, error) {
	if os.Getenv("POLYPOD_EXTERNAL_JOBS") == "1" {
		return nil, nil
	}
	queue, err := taskqueue.Open(filepath.Join(dataDir, "taskqueue.db"))
	if err != nil {
		return nil, fmt.Errorf("opening task queue: %w", err)
	}
	return queue, nil
}

// A headless consumer can stop after an error or cancel at any point. Never
// leave its stream producer blocked waiting for a receiver that has exited.
func sendStreamChunk(ctx context.Context, chunks chan<- adapter.StreamChunk, chunk adapter.StreamChunk) bool {
	select {
	case chunks <- chunk:
		return true
	case <-ctx.Done():
		return false
	}
}
