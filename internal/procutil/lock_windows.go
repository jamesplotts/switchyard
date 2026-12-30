//go:build windows

package procutil

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// ErrAlreadyLocked is returned when another Switchyard instance holds the data-directory lock.
var ErrAlreadyLocked = errors.New("already locked by another process")

// InstanceLock holds an OS-enforced exclusive lock on a file in Switchyard's data directory.
// The Windows kernel releases it automatically if the process exits or crashes.
type InstanceLock struct {
	handle syscall.Handle
}

// AcquireInstanceLock opens lockPath with exclusive share mode (FILE_SHARE_NONE).
// Returns ErrAlreadyLocked if another process currently holds it.
func AcquireInstanceLock(lockPath string) (*InstanceLock, error) {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return nil, err
	}
	p, err := syscall.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, // FILE_SHARE_NONE: exclusive lock while handle stays open
		nil,
		syscall.OPEN_ALWAYS,
		syscall.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		// ERROR_SHARING_VIOLATION (32) or ERROR_LOCK_VIOLATION (33)
		if errno, ok := err.(syscall.Errno); ok && (errno == 32 || errno == 33) {
			return nil, ErrAlreadyLocked
		}
		return nil, err
	}
	return &InstanceLock{handle: h}, nil
}

// Release closes the lock handle so another instance (e.g. a self-update child) can acquire it.
func (l *InstanceLock) Release() {
	if l == nil || l.handle == 0 || l.handle == syscall.InvalidHandle {
		return
	}
	_ = syscall.CloseHandle(l.handle)
	l.handle = 0
}
