//go:build unix

package chatgptauth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// E3 runs isolated CLI processes concurrently. Serialize just credential refresh,
// never inference, so rotating refresh tokens cannot race between those workers.
func (m *Manager) lockE3Credentials(ctx context.Context) (func(), error) {
	if os.Getenv("POLYPOD_EXTERNAL_JOBS") != "1" {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(m.store.path), 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(m.store.path+".refresh.lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}
