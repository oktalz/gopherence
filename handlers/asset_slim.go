package handlers

// Slim-image support for the compressed ("slim") PDF export. The export's
// headless browser attaches slimImagesHeader to every request it makes
// (CDP Network.setExtraHTTPHeaders), and serveAsset answers image requests
// carrying that header (loopback-only) with a downscaled, recompressed
// rendition. Chrome passes baseline JPEG data through into the PDF as
// DCTDecode, so the savings survive into the file — while text, fonts and
// vector content stay untouched. Everything here is stdlib-only.
//
// The contract throughout is "never fail the export over an optimization":
// any decode problem, unsupported format (webp/svg pass through), or a result
// that isn't meaningfully smaller falls back to the original bytes.

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	_ "image/gif" // register GIF for image.Decode; encode side never used
	"image/jpeg"
	"image/png"
	"strconv"
	"strings"
)

// slimImagesHeader carries the slim directive, e.g. "maxpx=1920,q=82".
// Honoured only for loopback peers (the export browser); everyone else gets
// the asset byte-for-byte.
const slimImagesHeader = "X-Slides-Slim-Images"

const (
	// slimMinBytes skips assets already too small to be worth recompressing.
	slimMinBytes = 16 << 10
	// slimMaxBytes / slimMaxPixels bound decode work so a pathological asset
	// (decompression bomb) can't eat the server; such files serve unchanged.
	slimMaxBytes  = 128 << 20
	slimMaxPixels = 64 << 20
	// slimSavingsNum/Den: substitute only when the re-encode saves ≥10%.
	// Guards against re-encoding already-tight JPEGs (pointless generation
	// loss) and small graphics where JPEG is bigger than the source PNG.
	slimSavingsNum, slimSavingsDen = 9, 10

	defaultSlimQuality = 82
)

// parseSlimHeader parses a "maxpx=N,q=N" directive. Missing keys fall back to
// defaults; values are clamped to sane ranges. ok is false only when the
// string contains no recognizable directive at all.
func parseSlimHeader(v string) (maxPx, quality int, ok bool) {
	maxPx, quality = 1920, defaultSlimQuality
	for kv := range strings.SplitSeq(v, ",") {
		k, val, found := strings.Cut(strings.TrimSpace(kv), "=")
		if !found {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(k) {
		case "maxpx":
			maxPx = min(max(n, 320), 8192)
			ok = true
		case "q":
			quality = min(max(n, 1), 100)
			ok = true
		}
	}
	return maxPx, quality, ok
}

// slimAsset produces a smaller rendition of an image asset: decoded, EXIF
// orientation baked in (re-encoding drops the EXIF segment Chrome would have
// honoured), downscaled so its longest side is ≤ maxPx, and re-encoded as
// JPEG (opaque) or PNG (alpha preserved). Returns ok=false when the asset
// should be served unchanged — non-raster or unsupported format, decode
// failure, or savings below the worthwhile threshold. Animated GIFs collapse
// to their first frame (a PDF page is static anyway).
func slimAsset(orig []byte, maxPx, quality int) (data []byte, contentType string, ok bool) {
	if len(orig) < slimMinBytes || len(orig) > slimMaxBytes {
		return nil, "", false
	}
	isJPEG := bytes.HasPrefix(orig, []byte{0xFF, 0xD8, 0xFF})
	isPNG := bytes.HasPrefix(orig, []byte("\x89PNG\r\n\x1a\n"))
	isGIF := bytes.HasPrefix(orig, []byte("GIF8"))
	if !isJPEG && !isPNG && !isGIF {
		return nil, "", false
	}

	cfg, _, err := image.DecodeConfig(bytes.NewReader(orig))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > slimMaxPixels {
		return nil, "", false
	}

	img, _, err := image.Decode(bytes.NewReader(orig))
	if err != nil {
		return nil, "", false
	}
	if isJPEG {
		if o := jpegOrientation(orig); o != 1 {
			img = applyOrientation(img, o)
		}
	}

	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if longest := max(w, h); longest > maxPx {
		tw := w * maxPx / longest
		th := h * maxPx / longest
		img = downscale(img, max(tw, 1), max(th, 1))
	}

	var out bytes.Buffer
	if (isPNG || isGIF) && hasAlpha(img) {
		enc := png.Encoder{CompressionLevel: png.BestCompression}
		if err := enc.Encode(&out, img); err != nil {
			return nil, "", false
		}
		contentType = "image/png"
	} else {
		if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, "", false
		}
		contentType = "image/jpeg"
	}
	if out.Len() >= len(orig)*slimSavingsNum/slimSavingsDen {
		return nil, "", false
	}
	return out.Bytes(), contentType, true
}

// hasAlpha reports whether any pixel is not fully opaque. Fast paths for the
// concrete types stdlib decoders produce; the fallback scans via RGBA().
func hasAlpha(img image.Image) bool {
	switch im := img.(type) {
	case *image.YCbCr, *image.Gray, *image.Gray16, *image.CMYK:
		return false
	case *image.NRGBA:
		for i := 3; i < len(im.Pix); i += 4 {
			if im.Pix[i] != 0xFF {
				return true
			}
		}
		return false
	case *image.RGBA:
		for i := 3; i < len(im.Pix); i += 4 {
			if im.Pix[i] != 0xFF {
				return true
			}
		}
		return false
	case *image.Paletted:
		for _, c := range im.Palette {
			if _, _, _, a := c.RGBA(); a != 0xFFFF {
				return true
			}
		}
		return false
	}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if _, _, _, a := img.At(x, y).RGBA(); a != 0xFFFF {
				return true
			}
		}
	}
	return false
}

// downscale shrinks src to tw×th with area (box) averaging — the right filter
// for pure downscales, no ringing. Averages alpha-premultiplied values (what
// RGBA() returns), which is the correct space for resampling.
func downscale(src image.Image, tw, th int) *image.RGBA {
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
			dst.SetRGBA(dx, dy, color.RGBA{
				R: uint8(r / n >> 8),
				G: uint8(g / n >> 8),
				B: uint8(b / n >> 8),
				A: uint8(a / n >> 8),
			})
		}
	}
	return dst
}

// applyOrientation bakes an EXIF orientation (2–8) into pixels so the
// re-encoded image renders the way Chrome would have rendered the original
// (CSS image-orientation: from-image is the default).
func applyOrientation(src image.Image, o int) image.Image {
	sb := src.Bounds()
	w, h := sb.Dx(), sb.Dy()
	at := func(x, y int) color.Color { return src.At(sb.Min.X+x, sb.Min.Y+y) }

	var dw, dh int
	var pick func(x, y int) color.Color
	switch o {
	case 2: // mirror horizontal
		dw, dh = w, h
		pick = func(x, y int) color.Color { return at(w-1-x, y) }
	case 3: // rotate 180°
		dw, dh = w, h
		pick = func(x, y int) color.Color { return at(w-1-x, h-1-y) }
	case 4: // mirror vertical
		dw, dh = w, h
		pick = func(x, y int) color.Color { return at(x, h-1-y) }
	case 5: // transpose
		dw, dh = h, w
		pick = func(x, y int) color.Color { return at(y, x) }
	case 6: // rotate 90° CW
		dw, dh = h, w
		pick = func(x, y int) color.Color { return at(y, h-1-x) }
	case 7: // transverse
		dw, dh = h, w
		pick = func(x, y int) color.Color { return at(w-1-y, h-1-x) }
	case 8: // rotate 270° CW
		dw, dh = h, w
		pick = func(x, y int) color.Color { return at(w-1-y, x) }
	default:
		return src
	}

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for y := range dh {
		for x := range dw {
			dst.Set(x, y, pick(x, y))
		}
	}
	return dst
}

// jpegOrientation extracts the EXIF orientation tag (1–8) from a JPEG, or 1
// when absent/unparseable. Minimal parse: walk segments to APP1 "Exif",
// then read IFD0 looking for tag 0x0112.
func jpegOrientation(data []byte) int {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 1
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 1
		}
		marker := data[i+1]
		if marker == 0xFF { // padding
			i++
			continue
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) { // standalone
			i += 2
			continue
		}
		if marker == 0xDA { // start of scan — no EXIF past this point
			return 1
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		if segLen < 2 || i+2+segLen > len(data) {
			return 1
		}
		if marker == 0xE1 {
			seg := data[i+4 : i+2+segLen]
			if bytes.HasPrefix(seg, []byte("Exif\x00\x00")) {
				return exifOrientation(seg[6:])
			}
		}
		i += 2 + segLen
	}
	return 1
}

// exifOrientation reads tag 0x0112 from IFD0 of a TIFF blob (the body of a
// JPEG APP1 Exif segment). Returns 1 on anything unexpected.
func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch {
	case tiff[0] == 'I' && tiff[1] == 'I':
		bo = binary.LittleEndian
	case tiff[0] == 'M' && tiff[1] == 'M':
		bo = binary.BigEndian
	default:
		return 1
	}
	if bo.Uint16(tiff[2:4]) != 42 {
		return 1
	}
	ifd := int(bo.Uint32(tiff[4:8]))
	if ifd < 0 || ifd+2 > len(tiff) {
		return 1
	}
	n := int(bo.Uint16(tiff[ifd : ifd+2]))
	for e := range n {
		off := ifd + 2 + e*12
		if off+12 > len(tiff) {
			return 1
		}
		if bo.Uint16(tiff[off:off+2]) != 0x0112 {
			continue
		}
		if bo.Uint16(tiff[off+2:off+4]) != 3 { // type SHORT
			return 1
		}
		if v := int(bo.Uint16(tiff[off+8 : off+10])); v >= 1 && v <= 8 {
			return v
		}
		return 1
	}
	return 1
}
