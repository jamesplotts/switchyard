package appinstall

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"switchyard/internal/procutil"
	"switchyard/internal/server/web"
)

// Status describes whether Switchyard is installed with desktop/menu shortcuts.
type Status struct {
	OS              string `json:"os"`
	InstalledBinary string `json:"installedBinary,omitempty"`
	MenuShortcut    string `json:"menuShortcut,omitempty"`
	DesktopShortcut string `json:"desktopShortcut,omitempty"`
	HasMenu         bool   `json:"hasMenu"`
	HasDesktop      bool   `json:"hasDesktop"`
}

// GetStatus inspects whether Switchyard's app-menu and desktop shortcuts exist.
func GetStatus() Status {
	st := Status{OS: runtime.GOOS}
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "linux":
		binPath := filepath.Join(home, ".local", "bin", "switchyard")
		menuPath := filepath.Join(home, ".local", "share", "applications", "switchyard.desktop")
		deskPath := filepath.Join(home, "Desktop", "Switchyard.desktop")
		if fileExists(binPath) {
			st.InstalledBinary = binPath
		}
		if fileExists(menuPath) {
			st.MenuShortcut = menuPath
			st.HasMenu = true
		}
		if fileExists(deskPath) {
			st.DesktopShortcut = deskPath
			st.HasDesktop = true
		}
	case "windows":
		localApp := os.Getenv("LOCALAPPDATA")
		appData := os.Getenv("APPDATA")
		binPath := filepath.Join(localApp, "Switchyard", "Switchyard.exe")
		menuPath := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Switchyard.lnk")
		deskPath := filepath.Join(home, "Desktop", "Switchyard.lnk")
		if fileExists(binPath) {
			st.InstalledBinary = binPath
		}
		if fileExists(menuPath) {
			st.MenuShortcut = menuPath
			st.HasMenu = true
		}
		if fileExists(deskPath) {
			st.DesktopShortcut = deskPath
			st.HasDesktop = true
		}
	case "darwin":
		appPath := filepath.Join(home, "Applications", "Switchyard.app")
		if !fileExists(appPath) {
			appPath = "/Applications/Switchyard.app"
		}
		if fileExists(appPath) {
			st.InstalledBinary = appPath
			st.MenuShortcut = appPath
			st.HasMenu = true
		}
	}
	return st
}

// Install copies the current binary into the standard per-user app location and creates
// an Application Menu / Start Menu entry (and optional Desktop shortcut) with the Switchyard icon.
func Install(createDesktop bool) (Status, error) {
	exePath, err := os.Executable()
	if err != nil {
		return Status{}, fmt.Errorf("could not locate current executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}

	switch runtime.GOOS {
	case "linux":
		return installLinux(exePath, createDesktop)
	case "windows":
		return installWindows(exePath, createDesktop)
	case "darwin":
		return installDarwin(exePath)
	default:
		return Status{}, fmt.Errorf("shortcut installation is not supported on %s", runtime.GOOS)
	}
}

// Uninstall removes Switchyard's desktop/menu shortcuts (without deleting user config or mods).
func Uninstall() (Status, error) {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "linux":
		_ = os.Remove(filepath.Join(home, ".local", "share", "applications", "switchyard.desktop"))
		_ = os.Remove(filepath.Join(home, "Desktop", "Switchyard.desktop"))
		_ = os.Remove(filepath.Join(home, ".local", "share", "icons", "hicolor", "scalable", "apps", "switchyard.svg"))
		_ = os.Remove(filepath.Join(home, ".local", "share", "icons", "hicolor", "64x64", "apps", "switchyard.png"))
		refreshLinuxDesktopDB(home)
	case "windows":
		appData := os.Getenv("APPDATA")
		_ = os.Remove(filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Switchyard.lnk"))
		_ = os.Remove(filepath.Join(home, "Desktop", "Switchyard.lnk"))
		// Also try OneDrive Desktop if present.
		_ = os.Remove(filepath.Join(home, "OneDrive", "Desktop", "Switchyard.lnk"))
		unregisterProtocolWindows()
	case "darwin":
		_ = os.RemoveAll(filepath.Join(home, "Applications", "Switchyard.app"))
	}
	return GetStatus(), nil
}

func installLinux(exePath string, createDesktop bool) (Status, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return Status{}, fmt.Errorf("cannot determine home directory")
	}

	binDir := filepath.Join(home, ".local", "bin")
	targetBin := filepath.Join(binDir, "switchyard")
	if err := copyBinaryIfDifferent(exePath, targetBin); err != nil {
		return Status{}, err
	}

	// Install SVG + 64x64 PNG icons into hicolor theme.
	svgDir := filepath.Join(home, ".local", "share", "icons", "hicolor", "scalable", "apps")
	pngDir := filepath.Join(home, ".local", "share", "icons", "hicolor", "64x64", "apps")
	_ = os.MkdirAll(svgDir, 0o755)
	_ = os.MkdirAll(pngDir, 0o755)

	if svgBytes, err := web.Assets.ReadFile("favicon.svg"); err == nil {
		_ = os.WriteFile(filepath.Join(svgDir, "switchyard.svg"), svgBytes, 0o644)
	}
	if pngBytes, err := RenderPNGIcon(64); err == nil {
		_ = os.WriteFile(filepath.Join(pngDir, "switchyard.png"), pngBytes, 0o644)
	}

	desktopEntry := fmt.Sprintf(`[Desktop Entry]
Type=Application
Version=1.0
Name=Switchyard
GenericName=Railroader Git Mod Manager
Comment=Track Git mod repositories and install updates to Railroader
Exec="%s" %%u
Icon=switchyard
Terminal=false
Categories=Game;Utility;
MimeType=x-scheme-handler/switchyard;
StartupNotify=true
`, targetBin)

	appsDir := filepath.Join(home, ".local", "share", "applications")
	if err := os.MkdirAll(appsDir, 0o755); err != nil {
		return Status{}, err
	}
	menuPath := filepath.Join(appsDir, "switchyard.desktop")
	if err := os.WriteFile(menuPath, []byte(desktopEntry), 0o755); err != nil {
		return Status{}, err
	}

	if createDesktop {
		deskDir := filepath.Join(home, "Desktop")
		if st, err := os.Stat(deskDir); err == nil && st.IsDir() {
			deskPath := filepath.Join(deskDir, "Switchyard.desktop")
			_ = os.WriteFile(deskPath, []byte(desktopEntry), 0o755)
			// Mark trusted on GNOME/KDE if gio is available.
			if gio, err := exec.LookPath("gio"); err == nil {
				_ = exec.Command(gio, "set", deskPath, "metadata::trusted", "true").Run()
			}
		}
	}

	refreshLinuxDesktopDB(home)
	return GetStatus(), nil
}

func refreshLinuxDesktopDB(home string) {
	if cmd, err := exec.LookPath("update-desktop-database"); err == nil {
		_ = exec.Command(cmd, filepath.Join(home, ".local", "share", "applications")).Run()
	}
	if cmd, err := exec.LookPath("xdg-mime"); err == nil {
		_ = exec.Command(cmd, "default", "switchyard.desktop", "x-scheme-handler/switchyard").Run()
	}
	if cmd, err := exec.LookPath("gtk-update-icon-cache"); err == nil {
		_ = exec.Command(cmd, "-f", "-t", filepath.Join(home, ".local", "share", "icons", "hicolor")).Run()
	}
}

func installWindows(exePath string, createDesktop bool) (Status, error) {
	localApp := os.Getenv("LOCALAPPDATA")
	appData := os.Getenv("APPDATA")
	if localApp == "" || appData == "" {
		return Status{}, fmt.Errorf("LOCALAPPDATA or APPDATA not set")
	}

	installDir := filepath.Join(localApp, "Switchyard")
	if err := os.MkdirAll(installDir, 0o755); err != nil {
		return Status{}, err
	}
	targetBin := filepath.Join(installDir, "Switchyard.exe")
	if err := copyBinaryIfDifferent(exePath, targetBin); err != nil {
		return Status{}, err
	}

	iconPath := filepath.Join(installDir, "switchyard.ico")
	if icoBytes, err := RenderICOIcon(); err == nil {
		_ = os.WriteFile(iconPath, icoBytes, 0o644)
	}

	menuShortcut := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Switchyard.lnk")
	if err := createWindowsLNK(menuShortcut, targetBin, iconPath); err != nil {
		return Status{}, fmt.Errorf("failed to create Start Menu shortcut: %w", err)
	}

	if createDesktop {
		psScript := fmt.Sprintf(`$d = [Environment]::GetFolderPath('Desktop'); $s = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path $d 'Switchyard.lnk')); $s.TargetPath = '%s'; $s.WorkingDirectory = '%s'; $s.IconLocation = '%s'; $s.Description = 'Railroader Git Mod Manager'; $s.Save()`,
			escapePS(targetBin), escapePS(installDir), escapePS(iconPath))
		cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", psScript)
		procutil.HideWindow(cmd)
		_ = cmd.Run()
	}

	_ = registerProtocolWindows(targetBin)
	addDirToUserPathWindows(installDir)

	return GetStatus(), nil
}

func createWindowsLNK(lnkPath, targetBin, iconPath string) error {
	psScript := fmt.Sprintf(`$s = (New-Object -ComObject WScript.Shell).CreateShortcut('%s'); $s.TargetPath = '%s'; $s.WorkingDirectory = '%s'; $s.IconLocation = '%s'; $s.Description = 'Railroader Git Mod Manager'; $s.Save()`,
		escapePS(lnkPath), escapePS(targetBin), escapePS(filepath.Dir(targetBin)), escapePS(iconPath))
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", psScript)
	procutil.HideWindow(cmd)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func escapePS(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func installDarwin(exePath string) (Status, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Status{}, err
	}
	appDir := filepath.Join(home, "Applications", "Switchyard.app")
	macosDir := filepath.Join(appDir, "Contents", "MacOS")
	resDir := filepath.Join(appDir, "Contents", "Resources")
	if err := os.MkdirAll(macosDir, 0o755); err != nil {
		return Status{}, err
	}
	if err := os.MkdirAll(resDir, 0o755); err != nil {
		return Status{}, err
	}

	targetBin := filepath.Join(macosDir, "Switchyard")
	if err := copyBinaryIfDifferent(exePath, targetBin); err != nil {
		return Status{}, err
	}
	if pngBytes, err := RenderPNGIcon(256); err == nil {
		_ = os.WriteFile(filepath.Join(resDir, "Switchyard.png"), pngBytes, 0o644)
	}

	plist := `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>CFBundleName</key><string>Switchyard</string>
  <key>CFBundleDisplayName</key><string>Switchyard</string>
  <key>CFBundleIdentifier</key><string>io.github.jamesplotts.switchyard</string>
  <key>CFBundleVersion</key><string>0.1.0</string>
  <key>CFBundleExecutable</key><string>Switchyard</string>
  <key>CFBundlePackageType</key><string>APPL</string>
  <key>CFBundleURLTypes</key>
  <array>
    <dict>
      <key>CFBundleURLName</key><string>Switchyard Protocol</string>
      <key>CFBundleURLSchemes</key>
      <array>
        <string>switchyard</string>
      </array>
    </dict>
  </array>
</dict>
</plist>
`
	if err := os.WriteFile(filepath.Join(appDir, "Contents", "Info.plist"), []byte(plist), 0o644); err != nil {
		return Status{}, err
	}
	return GetStatus(), nil
}

func copyBinaryIfDifferent(src, dst string) error {
	cleanSrc := filepath.Clean(src)
	cleanDst := filepath.Clean(dst)
	if runtime.GOOS == "windows" {
		if strings.EqualFold(cleanSrc, cleanDst) {
			return nil
		}
	} else if cleanSrc == cleanDst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(cleanDst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(cleanSrc)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := cleanDst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, cleanDst); err != nil {
		_ = os.Remove(cleanDst)
		return os.Rename(tmp, cleanDst)
	}
	return nil
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
