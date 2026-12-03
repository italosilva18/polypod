package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/costa/polypod/internal/adapter"
	"github.com/costa/polypod/internal/ai"
	"github.com/costa/polypod/internal/conversation"
)

func TestExternalJobsDoesNotOpenOrRecoverQueue(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "1")
	for _, existing := range []bool{false, true} {
		t.Run(map[bool]string{false: "missing", true: "existing"}[existing], func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "taskqueue.db")
			if existing {
				if err := os.WriteFile(path, []byte("external queue sentinel"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			queue, err := openTaskQueueForRuntime(dir)
			if err != nil || queue != nil {
				t.Fatalf("external queue = %v, error = %v", queue, err)
			}
			body, err := os.ReadFile(path)
			if existing {
				if err != nil || string(body) != "external queue sentinel" {
					t.Fatalf("external queue changed: %q, error = %v", body, err)
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("internal queue unexpectedly created: %v", err)
			}
		})
	}
}

func TestInternalJobsStillOpensQueue(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "")
	dir := t.TempDir()
	queue, err := openTaskQueueForRuntime(dir)
	if err != nil || queue == nil {
		t.Fatalf("internal queue = %v, error = %v", queue, err)
	}
	if err := queue.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "taskqueue.db")); err != nil {
		t.Fatal(err)
	}
}

func TestInternalJobsPropagatesQueueFailure(t *testing.T) {
	t.Setenv("POLYPOD_EXTERNAL_JOBS", "")
	dir := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(dir, []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	if queue, err := openTaskQueueForRuntime(dir); err == nil || queue != nil {
		t.Fatalf("queue = %v, error = %v", queue, err)
	}
}

func TestStreamProducerStopsWhenConsumerCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chunks := make(chan adapter.StreamChunk)
	finished := make(chan bool, 1)
	go func() {
		finished <- sendStreamChunk(ctx, chunks, adapter.StreamChunk{Delta: "synthetic"})
	}()
	cancel()
	select {
	case sent := <-finished:
		if sent {
			t.Fatal("unreceived chunk reported as sent")
		}
	case <-time.After(time.Second):
		t.Fatal("stream producer remained blocked after cancellation")
	}
}

func TestStreamProducerPreservesMetadata(t *testing.T) {
	chunks := make(chan adapter.StreamChunk, 1)
	if !sendStreamChunk(context.Background(), chunks, adapter.StreamChunk{SessionPersisted: true}) {
		t.Fatal("metadata was not sent")
	}
	if chunk := <-chunks; !chunk.SessionPersisted || chunk.Done || chunk.Error != nil {
		t.Fatalf("unexpected metadata: %+v", chunk)
	}
}

func TestHandlersStopBeforeInferenceWhenUserTurnCannotPersist(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(map[bool]string{false: "inline", true: "stream"}[stream], func(t *testing.T) {
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			dir := filepath.Join(t.TempDir(), "sessions")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			store := conversation.NewStore(nil, nil, dir)
			manager := conversation.NewManager(store, logger)
			if _, err := manager.GetSession(context.Background(), "headless", "synthetic"); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir, dir+".backup"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dir, []byte("not a directory"), 0600); err != nil {
				t.Fatal(err)
			}
			// An absent model makes any accidental inference fail the test.
			service := ai.NewService(nil, nil, nil, "", nil, logger)
			msg := adapter.InMessage{Channel: "headless", UserID: "synthetic", Text: "synthetic"}
			if !stream {
				_, err := makeHandler(manager, service, nil, nil, nil, logger)(context.Background(), msg)
				if err == nil {
					t.Fatal("persistence failure was not propagated")
				}
				return
			}
			chunks := make(chan adapter.StreamChunk, 2)
			makeStreamHandler(manager, service, nil, nil, nil, logger, nil)(context.Background(), msg, chunks)
			chunk, ok := <-chunks
			if !ok || chunk.Error == nil || !chunk.Done || chunk.SessionPersisted {
				t.Fatalf("unexpected failure: %+v, open = %v", chunk, ok)
			}
			if _, ok := <-chunks; ok {
				t.Fatal("unexpected chunks after persistence failure")
			}
		})
	}
}

func TestShouldSkipMCPAutoStartForMemoryConsolidation(t *testing.T) {
	if !shouldSkipMCPAutoStart("1") || !shouldSkipMCPAutoStart(" 1 ") {
		t.Fatal("expected POLYPOD_CONSOLIDATE_MEMORY=1 to skip MCP auto-start")
	}
	if shouldSkipMCPAutoStart("") || shouldSkipMCPAutoStart("0") || shouldSkipMCPAutoStart("false") {
		t.Fatal("normal runtime must keep MCP auto-start enabled")
	}
}
