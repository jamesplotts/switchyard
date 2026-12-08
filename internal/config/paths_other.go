//go:build !windows

package config

import (
	"os"
	"path/filepath"
)

func detectPlatformDocuments() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	return []string{filepath.Join(home, "Documents")}
}
