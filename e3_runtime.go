package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/costa/polypod/internal/adapter"
	"github.com/costa/polypod/internal/taskqueue"
)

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
