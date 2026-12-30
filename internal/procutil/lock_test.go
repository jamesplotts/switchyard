package procutil

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestAcquireInstanceLockExclusive(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "instance.lock")

	first, err := AcquireInstanceLock(lockPath)
	if err != nil {
		t.Fatalf("first AcquireInstanceLock failed: %v", err)
	}
	defer first.Release()

	if second, err := AcquireInstanceLock(lockPath); !errors.Is(err, ErrAlreadyLocked) {
		if second != nil {
			second.Release()
		}
		t.Fatalf("expected ErrAlreadyLocked while first lock is held, got err=%v", err)
	}

	first.Release()

	third, err := AcquireInstanceLock(lockPath)
	if err != nil {
		t.Fatalf("expected lock acquire after Release to succeed, got: %v", err)
	}
	third.Release()
}
