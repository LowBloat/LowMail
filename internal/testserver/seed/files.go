package seed

import (
	"encoding/binary"
	"fmt"
	"hash/adler32"
	"hash/crc32"
	"strings"
)

// rgbPNG is an RGB image without compression, of less than 64 KiB: it has one
// stored block (RFC 1951). image/png would compress it, and could give other
// bytes with the next version of Go.
func rgbPNG(width, height int, pixel func(x, y int) [3]byte) string {
	var raw []byte
	for y := range height {
		raw = append(raw, 0) // No filter.
		for x := range width {
			rgb := pixel(x, y)
			raw = append(raw, rgb[:]...)
		}
	}
	data := []byte{0x78, 0x01, 1}
	data = binary.LittleEndian.AppendUint16(data, uint16(len(raw)))
	data = binary.LittleEndian.AppendUint16(data, ^uint16(len(raw)))
	data = append(data, raw...)
	data = binary.BigEndian.AppendUint32(data, adler32.Checksum(raw))

	header := binary.BigEndian.AppendUint32(nil, uint32(width))
	header = binary.BigEndian.AppendUint32(header, uint32(height))
	header = append(header, 8, 2, 0, 0, 0)

	out := []byte("\x89PNG\r\n\x1a\n")
	for _, chunk := range []struct {
		kind string
		data []byte
	}{{"IHDR", header}, {"IDAT", data}, {"IEND", nil}} {
		out = binary.BigEndian.AppendUint32(out, uint32(len(chunk.data)))
		start := len(out)
		out = append(out, chunk.kind...)
		out = append(out, chunk.data...)
		out = binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(out[start:]))
	}
	return string(out)
}

func gradientPNG() string {
	return rgbPNG(48, 32, func(x, y int) [3]byte { return [3]byte{byte(x * 5), byte(y * 7), 180} })
}

func logoPNG() string {
	return rgbPNG(32, 32, func(x, y int) [3]byte {
		if 8 <= x && x < 24 && 8 <= y && y < 24 {
			return [3]byte{46, 125, 50}
		}
		return [3]byte{255, 255, 255}
	})
}

// pdf is a document with one page.
func pdf(title string) string {
	content := "BT /F1 20 Tf 72 760 Td (" + title + ") Tj ET\nBT /F1 12 Tf 72 730 Td (Gerado pelo LowMail test server) Tj ET\n"
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var out, table strings.Builder
	out.WriteString("%PDF-1.4\n")
	for i, object := range objects {
		fmt.Fprintf(&table, "%010d 00000 n \n", out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	start := out.Len()
	size := len(objects) + 1
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n%s", size, table.String())
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", size, start)
	return out.String()
}

// zipBlob looks like a ZIP file for as long as nobody opens it: after the
// signature come always the same random bytes.
func zipBlob(size int) string {
	out := []byte("PK\x03\x04\x14\x00\x00\x00\x08\x00")
	state := uint32(0x2545_f491)
	for len(out) < size {
		state ^= state << 13
		state ^= state >> 17
		state ^= state << 5
		out = append(out, byte(state))
	}
	return string(out)
}

// latin1 is text in ISO-8859-1.
func latin1(text string) string {
	var out []byte
	for _, char := range text {
		out = append(out, byte(char))
	}
	return string(out)
}
