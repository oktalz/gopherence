package pdf

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"regexp"
	"strconv"
	"testing"
)

// testJPEG encodes a solid-color w×h JPEG.
func testJPEG(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func TestJPEGDims(t *testing.T) {
	data := testJPEG(t, 320, 200, color.RGBA{R: 200, G: 30, B: 30, A: 255})
	w, h, comps, err := jpegDims(data)
	if err != nil {
		t.Fatalf("jpegDims: %v", err)
	}
	if w != 320 || h != 200 {
		t.Errorf("got %dx%d, want 320x200", w, h)
	}
	if comps != 3 {
		t.Errorf("components = %d, want 3", comps)
	}

	if _, _, _, err := jpegDims([]byte("not a jpeg")); err == nil {
		t.Error("expected error for non-JPEG input")
	}
	if _, _, _, err := jpegDims(data[:20]); err == nil {
		t.Error("expected error for truncated JPEG")
	}
}

func TestRasterPDF_Structure(t *testing.T) {
	pages := [][]byte{
		testJPEG(t, 192, 108, color.RGBA{R: 200, G: 30, B: 30, A: 255}),
		testJPEG(t, 192, 108, color.RGBA{R: 30, G: 30, B: 200, A: 255}),
		testJPEG(t, 192, 108, color.RGBA{R: 30, G: 200, B: 30, A: 255}),
	}
	out, err := RasterPDF(pages, 960, 540, "Deck — æøå")
	if err != nil {
		t.Fatalf("RasterPDF: %v", err)
	}

	if !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Fatal("output missing %PDF- header")
	}
	if !bytes.HasSuffix(out, []byte("%%EOF\n")) {
		t.Error("output missing EOF trailer")
	}
	if got := bytes.Count(out, []byte("/Type /Page ")); got != len(pages) {
		t.Errorf("page objects = %d, want %d", got, len(pages))
	}
	if got := bytes.Count(out, []byte("/DCTDecode")); got != len(pages) {
		t.Errorf("DCTDecode images = %d, want %d", got, len(pages))
	}
	if !bytes.Contains(out, fmt.Appendf(nil, "/Count %d", len(pages))) {
		t.Error("Pages /Count missing or wrong")
	}
	// Raw JPEG bytes must be embedded untouched.
	for i, p := range pages {
		if !bytes.Contains(out, p) {
			t.Errorf("page %d JPEG bytes not embedded verbatim", i+1)
		}
	}

	// Every xref offset must point at the "N 0 obj" it claims to.
	m := regexp.MustCompile(`(?s)xref\n0 (\d+)\n(.*?)trailer`).FindSubmatch(out)
	if m == nil {
		t.Fatal("xref table not found")
	}
	nObjs, _ := strconv.Atoi(string(m[1]))
	entries := bytes.Split(bytes.TrimSuffix(m[2], []byte("\n")), []byte("\n"))
	if len(entries) != nObjs {
		t.Fatalf("xref entries = %d, want %d", len(entries), nObjs)
	}
	for num := 1; num < nObjs; num++ {
		off, err := strconv.Atoi(string(entries[num][:10]))
		if err != nil {
			t.Fatalf("xref entry %d: %v", num, err)
		}
		want := fmt.Appendf(nil, "%d 0 obj\n", num)
		if !bytes.HasPrefix(out[off:], want) {
			t.Errorf("xref offset for obj %d does not point at object header", num)
		}
	}

	// startxref must point at the xref table.
	sx := regexp.MustCompile(`startxref\n(\d+)\n`).FindSubmatch(out)
	if sx == nil {
		t.Fatal("startxref not found")
	}
	off, _ := strconv.Atoi(string(sx[1]))
	if !bytes.HasPrefix(out[off:], []byte("xref\n")) {
		t.Error("startxref does not point at xref table")
	}
}

func TestRasterPDF_Errors(t *testing.T) {
	if _, err := RasterPDF(nil, 960, 540, ""); err == nil {
		t.Error("expected error for zero pages")
	}
	if _, err := RasterPDF([][]byte{[]byte("junk")}, 960, 540, ""); err == nil {
		t.Error("expected error for non-JPEG page")
	}
	jpg := testJPEG(t, 8, 8, color.White)
	if _, err := RasterPDF([][]byte{jpg}, 0, 540, ""); err == nil {
		t.Error("expected error for zero page width")
	}
}
