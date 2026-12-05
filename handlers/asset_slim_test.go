package handlers

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/color/palette"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/oktalz/gopherence/store"
)

func TestParseSlimHeader(t *testing.T) {
	tests := []struct {
		in            string
		wantMax, want int
		wantOK        bool
	}{
		{"maxpx=1920,q=82", 1920, 82, true},
		{"q=50", 1920, 50, true},           // maxpx defaults
		{"maxpx=4000", 4000, 82, true},     // q defaults
		{"maxpx=10,q=500", 320, 100, true}, // clamped
		{" maxpx = 2560 , q = 70 ", 2560, 70, true},
		{"", 0, 0, false},
		{"nonsense", 0, 0, false},
		{"maxpx=abc", 0, 0, false},
	}
	for _, tt := range tests {
		maxPx, q, ok := parseSlimHeader(tt.in)
		if ok != tt.wantOK {
			t.Errorf("%q: ok=%v, want %v", tt.in, ok, tt.wantOK)
			continue
		}
		if ok && (maxPx != tt.wantMax || q != tt.want) {
			t.Errorf("%q: got maxpx=%d q=%d, want %d/%d", tt.in, maxPx, q, tt.wantMax, tt.want)
		}
	}
}

// noisyImage produces an image that compresses poorly as PNG (so encoded
// assets comfortably clear slimMinBytes) but fine as JPEG.
func noisyImage(w, h int, alpha bool) *image.NRGBA {
	rng := rand.New(rand.NewSource(42))
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			a := uint8(255)
			if alpha && x < w/2 {
				a = 128
			}
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(rng.Intn(256)), G: uint8(rng.Intn(256)), B: uint8(rng.Intn(256)), A: a,
			})
		}
	}
	return img
}

func encPNG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png encode: %v", err)
	}
	return buf.Bytes()
}

func encJPEG(t *testing.T, img image.Image, q int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
		t.Fatalf("jpeg encode: %v", err)
	}
	return buf.Bytes()
}

func decodeDims(t *testing.T, data []byte) (w, h int, format string) {
	t.Helper()
	cfg, f, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode slimmed output: %v", err)
	}
	return cfg.Width, cfg.Height, f
}

func TestSlimAsset_OpaquePNGBecomesDownscaledJPEG(t *testing.T) {
	orig := encPNG(t, noisyImage(3000, 1500, false))
	out, ct, ok := slimAsset(orig, 1920, 80)
	if !ok {
		t.Fatal("expected slimming to apply")
	}
	if ct != "image/jpeg" {
		t.Errorf("content type = %q, want image/jpeg", ct)
	}
	w, h, f := decodeDims(t, out)
	if f != "jpeg" || w != 1920 || h != 960 {
		t.Errorf("got %s %dx%d, want jpeg 1920x960", f, w, h)
	}
	if len(out) >= len(orig) {
		t.Errorf("no size win: %d -> %d", len(orig), len(out))
	}
}

func TestSlimAsset_AlphaPNGStaysPNG(t *testing.T) {
	orig := encPNG(t, noisyImage(2400, 1200, true))
	out, ct, ok := slimAsset(orig, 1200, 80)
	if !ok {
		t.Fatal("expected slimming to apply")
	}
	if ct != "image/png" {
		t.Fatalf("content type = %q, want image/png (alpha must survive)", ct)
	}
	w, h, f := decodeDims(t, out)
	if f != "png" || w != 1200 || h != 600 {
		t.Errorf("got %s %dx%d, want png 1200x600", f, w, h)
	}
	img, _, err := image.Decode(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, _, _, a := img.At(10, 300).RGBA(); a == 0xFFFF {
		t.Error("left half should still be semi-transparent after slimming")
	}
	if _, _, _, a := img.At(1100, 300).RGBA(); a != 0xFFFF {
		t.Error("right half should still be opaque after slimming")
	}
}

func TestSlimAsset_BigJPEGDownscaled(t *testing.T) {
	orig := encJPEG(t, noisyImage(4000, 2000, false), 95)
	out, ct, ok := slimAsset(orig, 1920, 80)
	if !ok {
		t.Fatal("expected slimming to apply")
	}
	if ct != "image/jpeg" {
		t.Errorf("content type = %q", ct)
	}
	w, h, _ := decodeDims(t, out)
	if w != 1920 || h != 960 {
		t.Errorf("got %dx%d, want 1920x960", w, h)
	}
}

func TestSlimAsset_PassThroughCases(t *testing.T) {
	// Tiny file: below slimMinBytes.
	if _, _, ok := slimAsset(encPNG(t, noisyImage(16, 16, false)), 1920, 80); ok {
		t.Error("tiny asset should pass through")
	}
	// Non-image (webp magic, junk body).
	fake := append([]byte("RIFF\x00\x00\x00\x00WEBP"), bytes.Repeat([]byte{7}, slimMinBytes)...)
	if _, _, ok := slimAsset(fake, 1920, 80); ok {
		t.Error("webp should pass through")
	}
	// Already-small, already-tight JPEG: re-encode can't save ≥10%.
	small := encJPEG(t, noisyImage(600, 400, false), 78)
	if len(small) > slimMinBytes {
		if _, _, ok := slimAsset(small, 1920, 80); ok {
			t.Error("tight small JPEG should pass through (no generation loss)")
		}
	}
}

// spliceOrientation inserts an EXIF APP1 segment with the given orientation
// right after SOI.
func spliceOrientation(t *testing.T, jpg []byte, o uint16) []byte {
	t.Helper()
	tiff := make([]byte, 0, 26)
	tiff = append(tiff, 'I', 'I', 42, 0)                  // little-endian TIFF
	tiff = binary.LittleEndian.AppendUint32(tiff, 8)      // IFD0 at offset 8
	tiff = binary.LittleEndian.AppendUint16(tiff, 1)      // 1 entry
	tiff = binary.LittleEndian.AppendUint16(tiff, 0x0112) // orientation tag
	tiff = binary.LittleEndian.AppendUint16(tiff, 3)      // SHORT
	tiff = binary.LittleEndian.AppendUint32(tiff, 1)      // count
	tiff = binary.LittleEndian.AppendUint16(tiff, o)      // value
	tiff = append(tiff, 0, 0)                             // value padding
	tiff = binary.LittleEndian.AppendUint32(tiff, 0)      // no next IFD

	payload := append([]byte("Exif\x00\x00"), tiff...)
	seg := []byte{0xFF, 0xE1, byte((len(payload) + 2) >> 8), byte(len(payload) + 2)}
	seg = append(seg, payload...)

	out := append([]byte{}, jpg[:2]...)
	out = append(out, seg...)
	return append(out, jpg[2:]...)
}

func TestJPEGOrientation(t *testing.T) {
	plain := encJPEG(t, noisyImage(64, 64, false), 80)
	if got := jpegOrientation(plain); got != 1 {
		t.Errorf("no EXIF: got %d, want 1", got)
	}
	for _, o := range []uint16{2, 3, 6, 8} {
		if got := jpegOrientation(spliceOrientation(t, plain, o)); got != int(o) {
			t.Errorf("orientation %d: got %d", o, got)
		}
	}
	if got := jpegOrientation([]byte("junk")); got != 1 {
		t.Errorf("junk: got %d, want 1", got)
	}
}

func TestApplyOrientation(t *testing.T) {
	// [red | green] horizontal strip.
	src := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	red := color.NRGBA{R: 255, A: 255}
	green := color.NRGBA{G: 255, A: 255}
	src.SetNRGBA(0, 0, red)
	src.SetNRGBA(1, 0, green)

	eq := func(c color.Color, want color.NRGBA) bool {
		r, g, b, a := c.RGBA()
		wr, wg, wb, wa := want.RGBA()
		return r == wr && g == wg && b == wb && a == wa
	}

	// Mirror horizontal: [green | red].
	m := applyOrientation(src, 2)
	if !eq(m.At(0, 0), green) || !eq(m.At(1, 0), red) {
		t.Error("orientation 2 (mirror-H) wrong")
	}
	// Rotate 90 CW: vertical strip, red on top.
	r90 := applyOrientation(src, 6)
	if r90.Bounds().Dx() != 1 || r90.Bounds().Dy() != 2 {
		t.Fatalf("orientation 6 dims = %v", r90.Bounds())
	}
	if !eq(r90.At(0, 0), red) || !eq(r90.At(0, 1), green) {
		t.Error("orientation 6 (90 CW) wrong")
	}
	// Rotate 270 CW: vertical strip, green on top.
	r270 := applyOrientation(src, 8)
	if !eq(r270.At(0, 0), green) || !eq(r270.At(0, 1), red) {
		t.Error("orientation 8 (270 CW) wrong")
	}
}

func TestSlimAsset_BakesEXIFOrientation(t *testing.T) {
	// Landscape 2:1 noisy JPEG tagged "rotate 90 CW" must come out portrait.
	orig := spliceOrientation(t, encJPEG(t, noisyImage(2000, 1000, false), 95), 6)
	out, _, ok := slimAsset(orig, 800, 80)
	if !ok {
		t.Fatal("expected slimming to apply")
	}
	w, h, _ := decodeDims(t, out)
	if w != 400 || h != 800 {
		t.Errorf("got %dx%d, want 400x800 (portrait after baking orientation)", w, h)
	}
}

func TestDownscale_BoxAverage(t *testing.T) {
	// 4x4 made of four 2x2 solid blocks → 2x2 of exactly those colors.
	src := image.NewNRGBA(image.Rect(0, 0, 4, 4))
	blocks := [2][2]color.NRGBA{
		{{R: 255, A: 255}, {G: 255, A: 255}},
		{{B: 255, A: 255}, {R: 255, G: 255, A: 255}},
	}
	for y := range 4 {
		for x := range 4 {
			src.SetNRGBA(x, y, blocks[y/2][x/2])
		}
	}
	dst := downscale(src, 2, 2)
	for y := range 2 {
		for x := range 2 {
			want := blocks[y][x]
			r, g, b, a := dst.At(x, y).RGBA()
			wr, wg, wb, wa := want.RGBA()
			if r != wr || g != wg || b != wb || a != wa {
				t.Errorf("dst(%d,%d) = %v, want %v", x, y, dst.At(x, y), want)
			}
		}
	}
}

func TestServeAsset_SlimHeaderLoopbackOnly(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	orig := encPNG(t, noisyImage(3000, 1500, false))
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "big.png"), orig, 0o644); err != nil {
		t.Fatal(err)
	}
	d := &deps{st: st}

	get := func(header, remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/assets/big.png", nil)
		req.RemoteAddr = remote
		if header != "" {
			req.Header.Set(slimImagesHeader, header)
		}
		rec := httptest.NewRecorder()
		d.serveAsset(rec, req)
		return rec
	}

	// Loopback + header → slimmed JPEG.
	rec := get("maxpx=1920,q=80", "127.0.0.1:55555")
	if ct := rec.Header().Get("Content-Type"); ct != "image/jpeg" {
		t.Errorf("slim response Content-Type = %q, want image/jpeg", ct)
	}
	if rec.Body.Len() >= len(orig) {
		t.Error("slim response is not smaller than original")
	}

	// No header → original bytes.
	rec = get("", "127.0.0.1:55555")
	if !bytes.Equal(rec.Body.Bytes(), orig) {
		t.Error("plain request must serve the original bytes")
	}

	// Header from a non-loopback peer → original bytes.
	rec = get("maxpx=1920,q=80", "10.1.2.3:44444")
	if !bytes.Equal(rec.Body.Bytes(), orig) {
		t.Error("non-loopback request must serve the original bytes")
	}
}

// refDownscale is the previous, interface-based implementation, kept as the
// reference the fast path must match bit for bit.
func refDownscale(src image.Image, tw, th int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	for dy := range th {
		y0 := sb.Min.Y + dy*sh/th
		y1 := sb.Min.Y + (dy+1)*sh/th
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := range tw {
			x0 := sb.Min.X + dx*sw/tw
			x1 := sb.Min.X + (dx+1)*sw/tw
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var r, g, b, a, n uint64
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					pr, pg, pb, pa := src.At(x, y).RGBA()
					r += uint64(pr)
					g += uint64(pg)
					b += uint64(pb)
					a += uint64(pa)
					n++
				}
			}
			dst.SetRGBA(dx, dy, color.RGBA{R: uint8(r / n >> 8), G: uint8(g / n >> 8), B: uint8(b / n >> 8), A: uint8(a / n >> 8)})
		}
	}
	return dst
}

func TestDownscale_MatchesReference(t *testing.T) {
	alpha := noisyImage(301, 197, true) // NRGBA with alpha
	opaque := noisyImage(301, 197, false)
	jpg, err := jpeg.Decode(bytes.NewReader(encJPEG(t, opaque, 90))) // *image.YCbCr 4:2:0
	if err != nil {
		t.Fatal(err)
	}
	rgba := image.NewRGBA(alpha.Bounds())
	draw.Draw(rgba, rgba.Bounds(), alpha, image.Point{}, draw.Src)
	gray := image.NewGray(opaque.Bounds())
	draw.Draw(gray, gray.Bounds(), opaque, image.Point{}, draw.Src)
	pal := image.NewPaletted(opaque.Bounds(), palette.Plan9)
	draw.Draw(pal, pal.Bounds(), opaque, image.Point{}, draw.Src)
	cmyk := image.NewCMYK(opaque.Bounds()) // generic At() fallback
	draw.Draw(cmyk, cmyk.Bounds(), opaque, image.Point{}, draw.Src)

	imgs := map[string]image.Image{
		"nrgba": alpha, "ycbcr": jpg, "rgba": rgba, "gray": gray, "paletted": pal, "cmyk": cmyk,
		"ycbcr-sub": jpg.(*image.YCbCr).SubImage(image.Rect(13, 7, 290, 180)),
		"nrgba-sub": alpha.SubImage(image.Rect(5, 9, 211, 150)),
	}
	for name, img := range imgs {
		for _, sz := range [][2]int{{100, 66}, {37, 91}, {1, 1}, {150, 98}, {299, 196}} {
			got, want := downscale(img, sz[0], sz[1]), refDownscale(img, sz[0], sz[1])
			if !bytes.Equal(got.Pix, want.Pix) {
				t.Errorf("%s → %dx%d differs from reference", name, sz[0], sz[1])
			}
		}
	}
}

// Downscale-then-orient must give the oriented size, and the same picture
// (within box-filter rounding) as orient-then-downscale.
func TestSlimOrientationAfterDownscale(t *testing.T) {
	src := noisyImage(400, 200, false)
	for _, o := range []int{2, 3, 4, 5, 6, 7, 8} {
		a := applyOrientation(downscale(src, 100, 50), o)
		ref := applyOrientation(src, o)
		rb := ref.Bounds()
		b := refDownscale(ref, a.Bounds().Dx(), a.Bounds().Dy())
		if a.Bounds().Dx() != rb.Dx()/4 || a.Bounds().Dy() != rb.Dy()/4 {
			t.Fatalf("o=%d: got %v, want %dx%d", o, a.Bounds(), rb.Dx()/4, rb.Dy()/4)
		}
		if !bytes.Equal(a.(*image.RGBA).Pix, b.Pix) {
			t.Errorf("o=%d: downscale-then-orient differs from orient-then-downscale", o)
		}
	}
}

func BenchmarkSlimDownscale(b *testing.B) {
	src := noisyImage(6000, 4000, false) // 24 MP
	jpg, _ := jpeg.Decode(bytes.NewReader(func() []byte {
		var buf bytes.Buffer
		_ = jpeg.Encode(&buf, src, &jpeg.Options{Quality: 90})
		return buf.Bytes()
	}()))
	b.Run("new", func(b *testing.B) {
		for b.Loop() {
			downscale(jpg, 1920, 1280)
		}
	})
	b.Run("reference", func(b *testing.B) {
		for b.Loop() {
			refDownscale(jpg, 1920, 1280)
		}
	})
}
