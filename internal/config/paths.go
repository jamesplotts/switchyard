package config

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const RailroaderSteamAppID = "1683150"

// DetectedPath describes a candidate Railroader Mods folder found on the machine.
type DetectedPath struct {
	Path   string `json:"path"`
	Label  string `json:"label"`
	Exists bool   `json:"exists"`
}

// DefaultDataDir returns the default per-user Switchyard data/config directory.
func DefaultDataDir() string {
	if base, err := os.UserConfigDir(); err == nil && base != "" {
		return filepath.Join(base, "Switchyard")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".switchyard")
	}
	return ".switchyard"
}

// DetectRailroaderModsPaths probes standard Windows, Linux/Steam Proton (including libraryfolders.vdf),
// and macOS locations for Railroader's Mods directory.
func DetectRailroaderModsPaths() []DetectedPath {
	var candidates []DetectedPath
	seen := map[string]bool{}

	add := func(path, label string) {
		if strings.TrimSpace(path) == "" {
			return
		}
		clean := filepath.Clean(path)
		key := clean
		if runtime.GOOS == "windows" {
			key = strings.ToLower(clean)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		_, err := os.Stat(clean)
		candidates = append(candidates, DetectedPath{
			Path:   clean,
			Label:  label,
			Exists: err == nil,
		})
	}

	switch runtime.GOOS {
	case "windows":
		for i, doc := range detectPlatformDocuments() {
			label := "Windows Documents"
			if strings.Contains(strings.ToLower(doc), "onedrive") {
				label = "Windows OneDrive Documents"
			} else if i > 0 {
				label = "Windows Documents (alt)"
			}
			add(filepath.Join(doc, "Railroader", "Mods"), label)
		}
	case "linux":
		home, _ := os.UserHomeDir()
		steamRoots := []struct {
			root  string
			label string
		}{
			{filepath.Join(home, ".local", "share", "Steam"), "Steam Proton"},
			{filepath.Join(home, ".steam", "steam"), "Steam Proton (~/.steam)"},
			{filepath.Join(home, ".steam", "root"), "Steam Proton (~/.steam/root)"},
			{filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".local", "share", "Steam"), "Steam Flatpak Proton"},
			{filepath.Join(home, "snap", "steam", "common", ".local", "share", "Steam"), "Steam Snap Proton"},
		}

		// Collect all Steam library directories including extra drives from libraryfolders.vdf.
		var libDirs []struct {
			path  string
			label string
		}
		libSeen := map[string]bool{}
		addLib := func(p, label string) {
			if p == "" {
				return
			}
			c := filepath.Clean(p)
			if resolved, err := filepath.EvalSymlinks(c); err == nil {
				c = resolved
			}
			if libSeen[c] {
				return
			}
			libSeen[c] = true
			libDirs = append(libDirs, struct {
				path  string
				label string
			}{c, label})
		}

		for _, sr := range steamRoots {
			if st, err := os.Stat(sr.root); err == nil && st.IsDir() {
				addLib(sr.root, sr.label)
				for _, extra := range parseSteamLibraryFolders(filepath.Join(sr.root, "steamapps", "libraryfolders.vdf")) {
					addLib(extra, "Steam Library ("+filepath.Base(extra)+")")
				}
			}
		}

		for _, lib := range libDirs {
			pfxRailroader := filepath.Join(
				lib.path, "steamapps", "compatdata", RailroaderSteamAppID,
				"pfx", "drive_c", "users", "steamuser", "Documents", "Railroader",
			)
			modsDir := filepath.Join(pfxRailroader, "Mods")
			// Include if Mods exists OR the Railroader prefix exists.
			if _, err := os.Stat(modsDir); err == nil {
				add(modsDir, lib.label)
			} else if _, err := os.Stat(pfxRailroader); err == nil {
				add(modsDir, lib.label+" (will create Mods folder)")
			} else if _, err := os.Stat(filepath.Join(lib.path, "steamapps", "compatdata", RailroaderSteamAppID)); err == nil {
				add(modsDir, lib.label+" (Proton prefix found)")
			}
		}

		// Also scan common Linux Wine/Bottles prefixes for Railroader.
		if home != "" {
			extraGlobs := []string{
				filepath.Join(home, ".local", "share", "bottles", "bottles", "*", "drive_c", "users", "*", "Documents", "Railroader", "Mods"),
				filepath.Join(home, ".var", "app", "com.usebottles.bottles", "data", "bottles", "bottles", "*", "drive_c", "users", "*", "Documents", "Railroader", "Mods"),
			}
			for _, g := range extraGlobs {
				if matches, err := filepath.Glob(g); err == nil {
					for _, m := range matches {
						add(m, "Bottles / Wine Prefix")
					}
				}
			}
		}

		// Always provide a sensible default fallback if nothing existed yet.
		if len(candidates) == 0 && home != "" {
			add(
				filepath.Join(home, ".local", "share", "Steam", "steamapps", "compatdata", RailroaderSteamAppID, "pfx", "drive_c", "users", "steamuser", "Documents", "Railroader", "Mods"),
				"Default Steam Proton path",
			)
		}
	case "darwin":
		home, _ := os.UserHomeDir()
		if home != "" {
			// Scan CrossOver, Whisky, and Wine bottles where macOS players run Railroader.
			macGlobs := []struct {
				pattern string
				label   string
			}{
				{filepath.Join(home, "Library", "Application Support", "CrossOver", "Bottles", "*", "drive_c", "users", "*", "Documents", "Railroader", "Mods"), "macOS CrossOver Bottle"},
				{filepath.Join(home, "Library", "Containers", "com.isaacmarovitz.Whisky", "Bottles", "*", "drive_c", "users", "*", "Documents", "Railroader", "Mods"), "macOS Whisky Bottle"},
				{filepath.Join(home, "Games", "Heroic", "Prefixes", "*", "pfx", "drive_c", "users", "*", "Documents", "Railroader", "Mods"), "macOS Heroic / Wine Prefix"},
			}
			for _, mg := range macGlobs {
				if matches, err := filepath.Glob(mg.pattern); err == nil {
					for _, m := range matches {
						add(m, mg.label)
					}
				}
			}
		}
		for _, doc := range detectPlatformDocuments() {
			add(filepath.Join(doc, "Railroader", "Mods"), "macOS Documents")
		}
	default:
		for _, doc := range detectPlatformDocuments() {
			add(filepath.Join(doc, "Railroader", "Mods"), "Documents")
		}
	}

	return candidates
}

// BestModsDir returns the first existing Railroader Mods path, or the top candidate if none exist yet.
func BestModsDir() string {
	candidates := DetectRailroaderModsPaths()
	for _, c := range candidates {
		if c.Exists {
			return c.Path
		}
	}
	if len(candidates) > 0 {
		return candidates[0].Path
	}
	return ""
}

var vdfPathRe = regexp.MustCompile(`"path"\s+"([^"]+)"`)

func parseSteamLibraryFolders(vdfPath string) []string {
	raw, err := os.ReadFile(vdfPath)
	if err != nil {
		return nil
	}
	matches := vdfPathRe.FindAllStringSubmatch(string(raw), -1)
	var out []string
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		p := strings.ReplaceAll(m[1], `\\`, `\`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
