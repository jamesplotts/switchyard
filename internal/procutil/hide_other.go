//go:build !windows

package procutil

import (
	"os/exec"
	"syscall"
)

// HideWindow is a no-op on non-Windows platforms.
func HideWindow(_ *exec.Cmd) {}

// Detach starts cmd in its own session so it survives parent exit cleanly (e.g. self-update restart).
func Detach(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
}
