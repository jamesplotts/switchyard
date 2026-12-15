package manager

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"

	"switchyard/internal/forge"
)

func TestSelectSwitchyardAsset(t *testing.T) {
	base := "https://github.com/jamesplotts/switchyard/releases/download/v0.6.2/"
	assets := []forge.ReleaseAsset{
		{Name: "switchyard-0.6.2-linux-amd64.tar.gz", DownloadURL: base + "switchyard-0.6.2-linux-amd64.tar.gz"},
		{Name: "switchyard-0.6.2-linux-arm64.tar.gz", DownloadURL: base + "switchyard-0.6.2-linux-arm64.tar.gz"},
		{Name: "switchyard-0.6.2-darwin-arm64.tar.gz", DownloadURL: base + "switchyard-0.6.2-darwin-arm64.tar.gz"},
		{Name: "switchyard-0.6.2-windows-amd64.zip", DownloadURL: base + "switchyard-0.6.2-windows-amd64.zip"},
		{Name: "switchyard-0.6.2-windows-amd64.exe", DownloadURL: base + "switchyard-0.6.2-windows-amd64.exe"},
		{Name: "switchyard-0.6.2-source.zip", DownloadURL: "https://github.com/jamesplotts/switchyard/archive/refs/tags/v0.6.2.zip", IsSourceZip: true},
		{Name: "switchyard-0.6.2-linux-386.tar.gz", DownloadURL: "https://evil.example.com/switchyard-0.6.2-linux-386.tar.gz"},
	}

	if a := selectSwitchyardAsset(assets, "linux", "amd64"); a == nil || a.Name != "switchyard-0.6.2-linux-amd64.tar.gz" {
		t.Fatalf("linux/amd64 = %+v", a)
	}
	if a := selectSwitchyardAsset(assets, "darwin", "arm64"); a == nil || a.Name != "switchyard-0.6.2-darwin-arm64.tar.gz" {
		t.Fatalf("darwin/arm64 = %+v", a)
	}
	// Windows prefers direct .exe over .zip.
	if a := selectSwitchyardAsset(assets, "windows", "amd64"); a == nil || a.Name != "switchyard-0.6.2-windows-amd64.exe" {
		t.Fatalf("windows/amd64 = %+v", a)
	}
	// Untrusted host must be rejected.
	if a := selectSwitchyardAsset(assets, "linux", "386"); a != nil {
		t.Fatalf("expected untrusted asset rejected, got %+v", a)
	}
}

func TestReplaceExecutableFromTarGzAndZip(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "switchyard")
	if err := os.WriteFile(exe, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Build a synthetic ELF payload inside a .tar.gz.
	fakeELF := append([]byte{0x7f, 'E', 'L', 'F'}, bytes.Repeat([]byte{'A'}, 1024)...)
	var tgzBuf bytes.Buffer
	gw := gzip.NewWriter(&tgzBuf)
	tw := tar.NewWriter(gw)
	if err := tw.WriteHeader(&tar.Header{Name: "switchyard-0.6.2-linux-amd64", Mode: 0o755, Size: int64(len(fakeELF))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(fakeELF); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gw.Close()

	if err := replaceExecutableFromAsset(exe, "switchyard-0.6.2-linux-amd64.tar.gz", tgzBuf.Bytes(), "linux", 100); err != nil {
		t.Fatalf("replace from tar.gz failed: %v", err)
	}
	got, err := os.ReadFile(exe)
	if err != nil || !bytes.Equal(got, fakeELF) {
		t.Fatalf("replaced binary mismatch: len=%d err=%v", len(got), err)
	}
	if _, err := os.Stat(exe + ".old"); !os.IsNotExist(err) {
		t.Fatalf("expected .old removed on linux")
	}

	// Reject non-ELF (HTML error page) and ensure existing binary stays intact.
	if err := replaceExecutableFromAsset(exe, "switchyard-0.6.2-linux-amd64", []byte("<html>404</html>"+string(bytes.Repeat([]byte{'x'}, 200))), "linux", 100); err == nil {
		t.Fatalf("expected invalid ELF to be rejected")
	}
	got, _ = os.ReadFile(exe)
	if !bytes.Equal(got, fakeELF) {
		t.Fatalf("existing binary should be untouched after rejected update")
	}

	// Windows .zip extraction + PE magic verification.
	winExe := filepath.Join(dir, "Switchyard.exe")
	if err := os.WriteFile(winExe, []byte("old-win"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakePE := append([]byte{'M', 'Z'}, bytes.Repeat([]byte{'B'}, 1024)...)
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, err := zw.Create("switchyard-0.6.2-windows-amd64.exe")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(fakePE)
	_ = zw.Close()

	if err := replaceExecutableFromAsset(winExe, "switchyard-0.6.2-windows-amd64.zip", zipBuf.Bytes(), "windows", 100); err != nil {
		t.Fatalf("windows zip replace failed: %v", err)
	}
	gotWin, _ := os.ReadFile(winExe)
	if !bytes.Equal(gotWin, fakePE) {
		t.Fatalf("windows binary mismatch")
	}
	// On windows mode, .old backup stays until next startup cleanup.
	if _, err := os.Stat(winExe + ".old"); err != nil {
		t.Fatalf("expected .old backup kept on windows: %v", err)
	}
}
