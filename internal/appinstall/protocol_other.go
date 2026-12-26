//go:build !windows

package appinstall

// EnsureProtocolHandler is handled via .desktop / .app installation on non-Windows platforms.
func EnsureProtocolHandler() {}

func registerProtocolWindows(_ string) error { return nil }
func unregisterProtocolWindows()             {}
func addDirToUserPathWindows(_ string)       {}
