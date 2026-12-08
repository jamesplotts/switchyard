package appinstall

import (
	"bytes"
	"image/png"
	"testing"
)

func TestRenderPNGAndICOIcon(t *testing.T) {
	pngBytes, err := RenderPNGIcon(64)
	if err != nil {
		t.Fatalf("RenderPNGIcon failed: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		t.Fatalf("invalid PNG output: %v", err)
	}
	if img.Bounds().Dx() != 64 || img.Bounds().Dy() != 64 {
		t.Fatalf("unexpected PNG size: %v", img.Bounds())
	}

	icoBytes, err := RenderICOIcon()
	if err != nil {
		t.Fatalf("RenderICOIcon failed: %v", err)
	}
	// ICO header starts with 00 00 01 00 01 00
	if len(icoBytes) < 30 || icoBytes[2] != 1 || icoBytes[4] != 1 {
		t.Fatalf("invalid ICO header (len=%d)", len(icoBytes))
	}
}
