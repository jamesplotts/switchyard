//go:build windows

package appinstall

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

var (
	advapi32           = syscall.NewLazyDLL("advapi32.dll")
	procRegCreateKeyEx = advapi32.NewProc("RegCreateKeyExW")
	procRegSetValueEx  = advapi32.NewProc("RegSetValueExW")
	procRegDeleteTree  = advapi32.NewProc("RegDeleteTreeW")

	user32                 = syscall.NewLazyDLL("user32.dll")
	procSendMessageTimeout = user32.NewProc("SendMessageTimeoutW")
)

const (
	regKeyWrite      = 0x20006
	regKeyReadWrite  = 0x20019 | regKeyWrite
	hwndBroadcast    = 0xffff
	wmSettingChange  = 0x001A
	smtoAbortIfHung  = 0x0002
)

// EnsureProtocolHandler registers the switchyard:// URL protocol for the current user
// pointing at the running Switchyard binary (or the installed binary in %LOCALAPPDATA%\Switchyard).
// Uses direct Win32 registry calls (no elevation, no console window).
func EnsureProtocolHandler() {
	exePath, err := os.Executable()
	if err != nil || exePath == "" {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	// Prefer the installed Switchyard.exe if it already exists, unless we are running from it.
	if localApp := os.Getenv("LOCALAPPDATA"); localApp != "" {
		installed := filepath.Join(localApp, "Switchyard", "Switchyard.exe")
		if fileExists(installed) {
			exePath = installed
		}
	}
	_ = registerProtocolWindows(exePath)
}

func registerProtocolWindows(exePath string) error {
	cleanExe := filepath.Clean(exePath)
	if err := setHKCUString(`Software\Classes\switchyard`, "", "URL:Switchyard Protocol", syscall.REG_SZ); err != nil {
		return err
	}
	if err := setHKCUString(`Software\Classes\switchyard`, "URL Protocol", "", syscall.REG_SZ); err != nil {
		return err
	}
	_ = setHKCUString(`Software\Classes\switchyard\DefaultIcon`, "", cleanExe+",0", syscall.REG_SZ)
	return setHKCUString(`Software\Classes\switchyard\shell\open\command`, "", `"`+cleanExe+`" "%1"`, syscall.REG_SZ)
}

func unregisterProtocolWindows() {
	subkeyPtr, err := syscall.UTF16PtrFromString(`Software\Classes\switchyard`)
	if err != nil {
		return
	}
	_, _, _ = procRegDeleteTree.Call(
		uintptr(syscall.HKEY_CURRENT_USER),
		uintptr(unsafe.Pointer(subkeyPtr)),
	)
}

// addDirToUserPathWindows ensures dir is on the user's HKCU\Environment\Path so
// `switchyard` can be run from any terminal without changing directories.
func addDirToUserPathWindows(dir string) {
	dir = filepath.Clean(strings.TrimSpace(dir))
	if dir == "" {
		return
	}
	cur, valType, _ := readHKCUValue(`Environment`, "Path")
	for _, entry := range strings.Split(cur, ";") {
		if strings.EqualFold(filepath.Clean(strings.TrimSpace(entry)), dir) {
			return // already present
		}
	}
	var next string
	trimmed := strings.TrimRight(strings.TrimSpace(cur), ";")
	if trimmed == "" {
		next = dir
	} else {
		next = trimmed + ";" + dir
	}
	if valType != syscall.REG_SZ && valType != syscall.REG_EXPAND_SZ {
		valType = syscall.REG_EXPAND_SZ
	}
	if err := setHKCUString(`Environment`, "Path", next, valType); err != nil {
		return
	}
	// Notify Explorer / new terminals that user environment variables changed.
	if envPtr, err := syscall.UTF16PtrFromString("Environment"); err == nil {
		var result uintptr
		_, _, _ = procSendMessageTimeout.Call(
			hwndBroadcast,
			wmSettingChange,
			0,
			uintptr(unsafe.Pointer(envPtr)),
			smtoAbortIfHung,
			1000,
			uintptr(unsafe.Pointer(&result)),
		)
	}
}

func setHKCUString(subkey, valueName, value string, valType uint32) error {
	subkeyPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return err
	}
	var h syscall.Handle
	r1, _, _ := procRegCreateKeyEx.Call(
		uintptr(syscall.HKEY_CURRENT_USER),
		uintptr(unsafe.Pointer(subkeyPtr)),
		0,
		0,
		0,
		regKeyWrite,
		0,
		uintptr(unsafe.Pointer(&h)),
		0,
	)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	defer syscall.RegCloseKey(h)

	var namePtr *uint16
	if valueName != "" {
		namePtr, err = syscall.UTF16PtrFromString(valueName)
		if err != nil {
			return err
		}
	}
	utf16Val, err := syscall.UTF16FromString(value)
	if err != nil {
		return err
	}
	byteLen := uint32(len(utf16Val) * 2)
	r1, _, _ = procRegSetValueEx.Call(
		uintptr(h),
		uintptr(unsafe.Pointer(namePtr)),
		0,
		uintptr(valType),
		uintptr(unsafe.Pointer(&utf16Val[0])),
		uintptr(byteLen),
	)
	if r1 != 0 {
		return syscall.Errno(r1)
	}
	return nil
}

func readHKCUValue(subkey, valueName string) (string, uint32, error) {
	subkeyPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return "", 0, err
	}
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subkeyPtr, 0, syscall.KEY_QUERY_VALUE, &h); err != nil {
		return "", 0, err
	}
	defer syscall.RegCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return "", 0, err
	}
	var valType uint32
	var bufLen uint32
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &valType, nil, &bufLen); err != nil {
		return "", 0, err
	}
	if (valType != syscall.REG_SZ && valType != syscall.REG_EXPAND_SZ) || bufLen == 0 {
		return "", valType, nil
	}
	buf := make([]uint16, (bufLen+1)/2)
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &valType, (*byte)(unsafe.Pointer(&buf[0])), &bufLen); err != nil {
		return "", valType, err
	}
	return syscall.UTF16ToString(buf[:bufLen/2]), valType, nil
}
