package pdf

// Raster (compact) PDF assembly: one JPEG screenshot per page, embedded
// as-is via DCTDecode. Chrome's Page.printToPDF never downsamples or
// re-compresses raster content — every PNG/webp asset lands in the PDF at full
// intrinsic resolution, losslessly encoded — so image-heavy decks produce huge
// files. This path trades text selectability for a small, predictable size:
// each page is exactly one JPEG at the capture resolution and quality. Written
// by hand for the same reason as the CDP client: no new Go module deps.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"unicode/utf16"
)

// jpegDims parses the SOF header of a JPEG and returns width, height and the
// number of color components (1 = grayscale, 3 = YCbCr/RGB).
func jpegDims(data []byte) (w, h, components int, err error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return 0, 0, 0, errors.New("pdf: not a JPEG")
	}
	i := 2
	for i+4 <= len(data) {
		if data[i] != 0xFF {
			return 0, 0, 0, fmt.Errorf("pdf: bad JPEG marker at %d", i)
		}
		marker := data[i+1]
		// Standalone markers (no length): padding, RSTn, TEM.
		if marker == 0xFF {
			i++
			continue
		}
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			i += 2
			continue
		}
		segLen := int(binary.BigEndian.Uint16(data[i+2 : i+4]))
		// SOF0–SOF15 hold the frame header, except DHT (C4), JPG (C8), DAC (CC).
		if marker >= 0xC0 && marker <= 0xCF && marker != 0xC4 && marker != 0xC8 && marker != 0xCC {
			if i+9 >= len(data) || segLen < 8 {
				return 0, 0, 0, errors.New("pdf: truncated JPEG SOF")
			}
			h = int(binary.BigEndian.Uint16(data[i+5 : i+7]))
			w = int(binary.BigEndian.Uint16(data[i+7 : i+9]))
			components = int(data[i+9])
			if w <= 0 || h <= 0 {
				return 0, 0, 0, errors.New("pdf: JPEG has zero dimension")
			}
			return w, h, components, nil
		}
		i += 2 + segLen
	}
	return 0, 0, 0, errors.New("pdf: JPEG SOF not found")
}

// pdfTextString encodes s as a UTF-16BE hex string (<FEFF...>), which is valid
// for any content and sidesteps PDFDocEncoding escaping entirely.
func pdfTextString(s string) string {
	var b bytes.Buffer
	b.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteString(">")
	return b.String()
}

// RasterPDF assembles one PDF page per JPEG in pages, each image stretched to
// fill a wPt×hPt-point page (the caller derives the size from the deck canvas,
// same as the vector exporter's @page rule). title lands in the document Info
// dictionary; empty is fine.
func RasterPDF(pages [][]byte, wPt, hPt float64, title string) ([]byte, error) {
	if len(pages) == 0 {
		return nil, errors.New("pdf: no pages to assemble")
	}
	if wPt <= 0 || hPt <= 0 {
		return nil, errors.New("pdf: page size must be positive")
	}

	var buf bytes.Buffer
	// Binary-content comment line after the header, per the PDF spec's
	// recommendation, so transports treat the file as binary.
	buf.WriteString("%PDF-1.4\n%\xE2\xE3\xCF\xD3\n")

	// Object numbering: 1 = Catalog, 2 = Pages, 3 = Info, then a triple per
	// page: Page, Contents, Image XObject.
	const firstPageObj = 4
	nObjs := 3 + 3*len(pages)
	offsets := make([]int, nObjs+1) // 1-based

	writeObj := func(num int, body string) {
		offsets[num] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", num, body)
	}

	kids := &bytes.Buffer{}
	for i := range pages {
		fmt.Fprintf(kids, "%d 0 R ", firstPageObj+3*i)
	}
	writeObj(1, "<< /Type /Catalog /Pages 2 0 R >>")
	writeObj(2, fmt.Sprintf("<< /Type /Pages /Kids [ %s] /Count %d >>", kids.String(), len(pages)))
	writeObj(3, fmt.Sprintf("<< /Producer %s /Title %s >>",
		pdfTextString("Gopherence"), pdfTextString(title)))

	content := fmt.Sprintf("q %.4f 0 0 %.4f 0 0 cm /Im Do Q", wPt, hPt)
	for i, img := range pages {
		iw, ih, comps, err := jpegDims(img)
		if err != nil {
			return nil, fmt.Errorf("page %d: %w", i+1, err)
		}
		colorSpace := "/DeviceRGB"
		if comps == 1 {
			colorSpace = "/DeviceGray"
		} else if comps != 3 {
			return nil, fmt.Errorf("page %d: unsupported JPEG with %d components", i+1, comps)
		}

		pageObj := firstPageObj + 3*i
		contentObj := pageObj + 1
		imageObj := pageObj + 2

		writeObj(pageObj, fmt.Sprintf(
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.4f %.4f] "+
				"/Resources << /XObject << /Im %d 0 R >> >> /Contents %d 0 R >>",
			wPt, hPt, imageObj, contentObj))
		writeObj(contentObj, fmt.Sprintf(
			"<< /Length %d >>\nstream\n%s\nendstream", len(content), content))

		offsets[imageObj] = buf.Len()
		fmt.Fprintf(&buf,
			"%d 0 obj\n<< /Type /XObject /Subtype /Image /Width %d /Height %d "+
				"/ColorSpace %s /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n",
			imageObj, iw, ih, colorSpace, len(img))
		buf.Write(img)
		buf.WriteString("\nendstream\nendobj\n")
	}

	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 %d\n0000000000 65535 f \n", nObjs+1)
	for num := 1; num <= nObjs; num++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offsets[num])
	}
	fmt.Fprintf(&buf,
		"trailer\n<< /Size %d /Root 1 0 R /Info 3 0 R >>\nstartxref\n%d\n%%%%EOF\n",
		nObjs+1, xref)
	return buf.Bytes(), nil
}
