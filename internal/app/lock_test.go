package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLockSecondWriterWaitsAndFails(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	first, err := acquireLock(context.Background(), home, repo, time.Second)
	require.NoError(t, err)
	defer func() { _ = first.Close() }()
	start := time.Now()
	second, err := acquireLock(context.Background(), home, repo, 120*time.Millisecond)
	assert.Nil(t, second)
	assert.ErrorIs(t, err, ErrBusy)
	assert.GreaterOrEqual(t, time.Since(start), 100*time.Millisecond)
}

func TestLockReleasedWhenHolderCrashes(t *testing.T) {
	if os.Getenv("RIGGER_LOCK_CRASH_HELPER") == "1" {
		home, repo := os.Getenv("RIGGER_LOCK_HOME"), os.Getenv("RIGGER_LOCK_REPO")
		lock, err := AcquireLock(context.Background(), home, repo)
		if err != nil {
			os.Exit(2)
		}
		if err := os.WriteFile(os.Getenv("RIGGER_LOCK_READY"), []byte("ready"), 0o600); err != nil {
			os.Exit(3)
		}
		_ = lock
		os.Exit(17) // Deliberately skip Close to exercise kernel cleanup.
	}

	home, repo := t.TempDir(), t.TempDir()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockReleasedWhenHolderCrashes$")
	cmd.Env = append(os.Environ(), "RIGGER_LOCK_CRASH_HELPER=1", "RIGGER_LOCK_HOME="+home, "RIGGER_LOCK_REPO="+repo, "RIGGER_LOCK_READY="+ready)
	err := cmd.Run()
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr)
	assert.Equal(t, 17, exitErr.ExitCode())
	if _, err := os.Stat(ready); err != nil {
		t.Fatalf("holder did not acquire the lock: %v", err)
	}
	lock, err := acquireLock(context.Background(), home, repo, time.Second)
	require.NoError(t, err)
	require.NoError(t, lock.Close())
}
