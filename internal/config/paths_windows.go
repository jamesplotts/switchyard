//go:build windows

package config

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// detectPlatformDocuments queries the Windows Registry for the user's real Documents folder
// (which handles redirected/OneDrive Documents folders cleanly without CGO or external packages).
func detectPlatformDocuments() []string {
	var results []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		p = os.ExpandEnv(strings.ReplaceAll(p, "%USERPROFILE%", os.Getenv("USERPROFILE")))
		p = filepath.Clean(p)
		key := strings.ToLower(p)
		if !seen[key] {
			seen[key] = true
			results = append(results, p)
		}
	}

	keys := []string{
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders`,
		`HKCU\Software\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders`,
	}
	for _, k := range keys {
		out, err := exec.Command("reg", "query", k, "/v", "Personal").Output()
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if !strings.HasPrefix(strings.ToLower(line), "personal") {
				continue
			}
			// Format: Personal    REG_EXPAND_SZ    C:\Users\...\Documents
			fields := strings.Fields(line)
			if len(fields) >= 3 {
				// Rejoin from the 3rd token onward to preserve spaces in paths.
				idx := strings.Index(line, fields[1])
				if idx >= 0 {
					val := strings.TrimSpace(line[idx+len(fields[1]):])
					add(val)
				}
			}
		}
	}

	if home, err := os.UserHomeDir(); err == nil && home != "" {
		add(filepath.Join(home, "Documents"))
		add(filepath.Join(home, "OneDrive", "Documents"))
	}
	return results
}
