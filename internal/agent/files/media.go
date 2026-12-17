package files

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
)

const (
	// MaxBinaryFileReadBytes caps allowlisted binary media previews at 10 MiB.
	// Base64 encoding expands 10 MiB to ~13.3 MiB, fitting under Hub's 16 MiB frame limit.
	MaxBinaryFileReadBytes = 10 << 20 // 10 MiB

	mediaMagicProbeBytes = 512
)

// detectAllowedBinaryMIME inspects leading magic bytes (never trusting file extensions alone)
// and returns the canonical MIME type for allowlisted safe previewable binary media.
func detectAllowedBinaryMIME(probe []byte, relPath string) (string, bool) {
	switch {
	case len(probe) >= 8 && bytes.Equal(probe[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}):
		return "image/png", true
	case len(probe) >= 3 && probe[0] == 0xff && probe[1] == 0xd8 && probe[2] == 0xff:
		return "image/jpeg", true
	case len(probe) >= 6 && (bytes.Equal(probe[:6], []byte("GIF87a")) || bytes.Equal(probe[:6], []byte("GIF89a"))):
		return "image/gif", true
	case len(probe) >= 12 && bytes.Equal(probe[:4], []byte("RIFF")) && bytes.Equal(probe[8:12], []byte("WEBP")):
		return "image/webp", true
	case len(probe) >= 2 && probe[0] == 'B' && probe[1] == 'M' && strings.ToLower(filepath.Ext(relPath)) == ".bmp":
		return "image/bmp", true
	case len(probe) >= 4 && bytes.Equal(probe[:4], []byte{0x00, 0x00, 0x01, 0x00}):
		return "image/x-icon", true
	case isAVIFHeader(probe):
		return "image/avif", true
	case len(probe) >= 5 && bytes.Equal(probe[:5], []byte("%PDF-")):
		return "application/pdf", true
	default:
		return "", false
	}
}

// isAVIFHeader validates an ISO BMFF ftyp box declaring an avif/avis major or compatible brand.
func isAVIFHeader(probe []byte) bool {
	if len(probe) < 12 || !bytes.Equal(probe[4:8], []byte("ftyp")) {
		return false
	}
	boxSize := binary.BigEndian.Uint32(probe[0:4])
	end := len(probe)
	if boxSize != 0 {
		if boxSize < 12 {
			return false
		}
		if uint64(boxSize) < uint64(end) {
			end = int(boxSize)
		}
	}
	if isAVIFBrand(probe[8:12]) {
		return true
	}
	for off := 16; off+4 <= end; off += 4 {
		if isAVIFBrand(probe[off : off+4]) {
			return true
		}
	}
	return false
}

func isAVIFBrand(brand []byte) bool {
	return bytes.Equal(brand, []byte("avif")) || bytes.Equal(brand, []byte("avis"))
}

func isSVGContent(relPath string, raw []byte) bool {
	if strings.ToLower(filepath.Ext(relPath)) != ".svg" {
		return false
	}
	return bytes.Contains(bytes.ToLower(raw), []byte("<svg"))
}
