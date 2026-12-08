package appinstall

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"math"
)

// RenderPNGIcon renders a crisp 64x64 Switchyard icon (dark rounded tile, brass border,
// steel mainline rails, amber turnout rail, and green signal lamp) using only Go stdlib.
func RenderPNGIcon(size int) ([]byte, error) {
	if size <= 0 {
		size = 64
	}
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := float64(size) / 64.0

	bg := color.NRGBA{0x14, 0x19, 0x20, 0xff}
	border := color.NRGBA{0xe3, 0xa8, 0x4a, 0xa0}
	rail := color.NRGBA{0x8a, 0x97, 0xa8, 0xff}
	amber := color.NRGBA{0xe3, 0xa8, 0x4a, 0xff}
	green := color.NRGBA{0x38, 0xc1, 0x72, 0xff}
	glow := color.NRGBA{0xb7, 0xf5, 0xcf, 0xff}

	// Rounded rectangle background + subtle brass border.
	for y := 0; y < size; y++ {
		fy := float64(y) / scale
		for x := 0; x < size; x++ {
			fx := float64(x) / scale
			d := roundedRectSDF(fx-32, fy-32, 29, 29, 11)
			if d <= 0 {
				if d >= -2.4 {
					img.SetNRGBA(x, y, blendColor(bg, border))
				} else {
					img.SetNRGBA(x, y, bg)
				}
			}
		}
	}

	// Mainline vertical rails (x=16 and x=28, y=14..50).
	drawSegment(img, 16*scale, 14*scale, 16*scale, 50*scale, 2.3*scale, rail)
	drawSegment(img, 28*scale, 14*scale, 28*scale, 50*scale, 2.3*scale, rail)

	// Diverging turnout curves in amber.
	drawCurve(img, [2]float64{16, 44}, [2]float64{16, 30}, [2]float64{46, 15}, scale, 2.3*scale, amber)
	drawCurve(img, [2]float64{28, 46}, [2]float64{30, 34}, [2]float64{51, 22}, scale, 2.3*scale, amber)

	// Green signal lamp at (48, 46).
	drawCircle(img, 48*scale, 46*scale, 7.2*scale, green)
	drawCircle(img, 48*scale, 46*scale, 3.0*scale, glow)

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RenderICOIcon wraps a 64x64 PNG inside a standard Windows .ico container (Vista+ compatible).
func RenderICOIcon() ([]byte, error) {
	pngBytes, err := RenderPNGIcon(64)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	// ICONDIR (6 bytes): reserved=0, type=1 (icon), count=1
	_ = binary.Write(&buf, binary.LittleEndian, uint16(0))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))
	// ICONDIRENTRY (16 bytes)
	buf.WriteByte(64)                                             // width
	buf.WriteByte(64)                                             // height
	buf.WriteByte(0)                                              // color count
	buf.WriteByte(0)                                              // reserved
	_ = binary.Write(&buf, binary.LittleEndian, uint16(1))        // planes
	_ = binary.Write(&buf, binary.LittleEndian, uint16(32))       // bpp
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(pngBytes)))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(22))       // offset = 6 + 16
	buf.Write(pngBytes)
	return buf.Bytes(), nil
}

func roundedRectSDF(px, py, bx, by, r float64) float64 {
	qx := math.Abs(px) - bx + r
	qy := math.Abs(py) - by + r
	out := math.Hypot(math.Max(qx, 0), math.Max(qy, 0))
	in := math.Min(math.Max(qx, qy), 0)
	return out + in - r
}

func blendColor(dst, src color.NRGBA) color.NRGBA {
	a := float64(src.A) / 255.0
	inv := 1.0 - a
	return color.NRGBA{
		R: uint8(float64(src.R)*a + float64(dst.R)*inv),
		G: uint8(float64(src.G)*a + float64(dst.G)*inv),
		B: uint8(float64(src.B)*a + float64(dst.B)*inv),
		A: 0xff,
	}
}

func drawCircle(img *image.NRGBA, cx, cy, r float64, c color.NRGBA) {
	b := img.Bounds()
	minX := int(math.Max(float64(b.Min.X), math.Floor(cx-r-1)))
	maxX := int(math.Min(float64(b.Max.X-1), math.Ceil(cx+r+1)))
	minY := int(math.Max(float64(b.Min.Y), math.Floor(cy-r-1)))
	maxY := int(math.Min(float64(b.Max.Y-1), math.Ceil(cy+r+1)))
	for y := minY; y <= maxY; y++ {
		for x := minX; x <= maxX; x++ {
			if math.Hypot(float64(x)-cx, float64(y)-cy) <= r {
				img.SetNRGBA(x, y, c)
			}
		}
	}
}

func drawSegment(img *image.NRGBA, x1, y1, x2, y2, radius float64, c color.NRGBA) {
	steps := int(math.Hypot(x2-x1, y2-y1)*2) + 1
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		drawCircle(img, x1+(x2-x1)*t, y1+(y2-y1)*t, radius, c)
	}
}

func drawCurve(img *image.NRGBA, p0, p1, p2 [2]float64, scale, radius float64, c color.NRGBA) {
	const steps = 80
	for i := 0; i <= steps; i++ {
		t := float64(i) / float64(steps)
		u := 1 - t
		x := (u*u*p0[0] + 2*u*t*p1[0] + t*t*p2[0]) * scale
		y := (u*u*p0[1] + 2*u*t*p1[1] + t*t*p2[1]) * scale
		drawCircle(img, x, y, radius, c)
	}
}
