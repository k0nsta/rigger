package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const lockWait = 10 * time.Second

var ErrBusy = errors.New("setup repo is busy; try again shortly")

// Lock holds the per-repository writer lock until Close. The kernel releases
// the flock if this process exits, including on an unclean shutdown.
type Lock struct{ file *os.File }

// AcquireLock waits up to ten seconds for another writer on repo to finish.
func AcquireLock(ctx context.Context, home, repo string) (*Lock, error) {
	return acquireLock(ctx, home, repo, lockWait)
}

func acquireLock(ctx context.Context, home, repo string, wait time.Duration) (*Lock, error) {
	repo, err := filepath.Abs(repo)
	if err != nil {
		return nil, fmt.Errorf("resolve setup repo for lock: %w", err)
	}
	sum := sha256.Sum256([]byte(filepath.Clean(repo)))
	dir := filepath.Join(home, ".local", "state", "rigger")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create lock dir: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%x.lock", sum)), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open repo lock: %w", err)
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &Lock{file: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, fmt.Errorf("lock setup repo: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-deadline.C:
			_ = f.Close()
			return nil, ErrBusy
		case <-ticker.C:
		}
	}
}

// Close releases the lock and closes its backing file.
func (l *Lock) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	err := syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	closeErr := l.file.Close()
	l.file = nil
	if err != nil {
		return err
	}
	return closeErr
}
