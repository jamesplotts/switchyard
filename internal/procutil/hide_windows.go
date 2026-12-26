//go:build windows

package procutil

import (
	"os/exec"
	"syscall"
)

// createNoWindow is the Win32 CREATE_NO_WINDOW process creation flag.
// Setting both HideWindow and CREATE_NO_WINDOW prevents both conhost.exe and
// Windows 11's Windows Terminal from opening or flashing a console window when
// a -H=windowsgui binary spawns a console subprocess (git, powershell, etc.).
const (
	createNoWindow        = 0x08000000
	createNewProcessGroup = 0x00000200
)

// HideWindow configures cmd so Windows does not create or show a console window.
func HideWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

// Detach starts cmd in its own process group so a self-updated child survives parent exit cleanly.
func Detach(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroup
}
