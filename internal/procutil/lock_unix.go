//go:build !windows

package procutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrAlreadyLocked is returned when another Switchyard instance holds the data-directory lock.
var ErrAlreadyLocked = errors.New("already locked by another process")

// InstanceLock holds an OS-enforced exclusive flock on a file in Switchyard's data directory.
// The OS kernel releases it automatically if the process exits or crashes.
type InstanceLock struct {
	file *os.File
}

// AcquireInstanceLock opens lockPath and acquires a non-blocking exclusive flock.
// Returns ErrAlreadyLocked if another process currently holds it.
func AcquireInstanceLock(lockPath string) (*InstanceLock, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, ErrAlreadyLocked
		}
		return nil, err
	}
	return &InstanceLock{file: f}, nil
}

// Release unlocks and closes the lock file so another instance (e.g. a self-update child) can acquire it.
func (l *InstanceLock) Release() {
	if l == nil || l.file == nil {
		return
	}
	_ = syscall.Flock(int(l.file.Fd()), syscall.LOCK_UN)
	_ = l.file.Close()
	l.file = nil
}
