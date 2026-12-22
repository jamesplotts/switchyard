//go:build windows

package config

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// detectPlatformDocuments queries the Windows Registry directly via Win32 syscalls
// for the user's real Documents folder (handling redirected/OneDrive Documents
// without spawning reg.exe console subprocesses or requiring CGO).
func detectPlatformDocuments() []string {
	var results []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		p = expandWindowsEnv(p)
		p = filepath.Clean(p)
		key := strings.ToLower(p)
		if !seen[key] {
			seen[key] = true
			results = append(results, p)
		}
	}

	subkeys := []string{
		`Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`,
		`Software\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders`,
	}
	for _, k := range subkeys {
		if val, err := readHKCUString(k, "Personal"); err == nil && val != "" {
			add(val)
		}
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, "Documents"))
		add(filepath.Join(home, "OneDrive", "Documents"))
	}
	return results
}

func readHKCUString(subkey, valueName string) (string, error) {
	subkeyPtr, err := syscall.UTF16PtrFromString(subkey)
	if err != nil {
		return "", err
	}
	var h syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_CURRENT_USER, subkeyPtr, 0, syscall.KEY_QUERY_VALUE, &h); err != nil {
		return "", err
	}
	defer syscall.RegCloseKey(h)

	namePtr, err := syscall.UTF16PtrFromString(valueName)
	if err != nil {
		return "", err
	}
	var valType uint32
	var bufLen uint32
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &valType, nil, &bufLen); err != nil {
		return "", err
	}
	if (valType != syscall.REG_SZ && valType != syscall.REG_EXPAND_SZ) || bufLen == 0 {
		return "", nil
	}
	buf := make([]uint16, (bufLen+1)/2)
	if err := syscall.RegQueryValueEx(h, namePtr, nil, &valType, (*byte)(unsafe.Pointer(&buf[0])), &bufLen); err != nil {
		return "", err
	}
	return syscall.UTF16ToString(buf[:bufLen/2]), nil
}

// expandWindowsEnv expands %VAR% placeholders (used in REG_EXPAND_SZ values like %USERPROFILE%\Documents).
func expandWindowsEnv(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] == '%' {
			if end := strings.IndexByte(s[i+1:], '%'); end > 0 {
				name := s[i+1 : i+1+end]
				if val, ok := os.LookupEnv(name); ok {
					b.WriteString(val)
				} else {
					b.WriteString(s[i : i+2+end])
				}
				i += end + 2
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
