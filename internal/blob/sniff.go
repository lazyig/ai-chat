package blob

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	_ "image/gif"  // DecodeConfig
	_ "image/jpeg" // DecodeConfig
	_ "image/png"  // DecodeConfig
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/webp" // DecodeConfig
)

// Accepted attachment types.
const (
	MIMEPNG       = "image/png"
	MIMEJPEG      = "image/jpeg"
	MIMEWebP      = "image/webp"
	MIMEGIF       = "image/gif"
	MIMEPDF       = "application/pdf"
	MIMEWAV       = "audio/wav"
	MIMEMP3       = "audio/mpeg"
	MIMEM4A       = "audio/mp4"
	MIMEAudioWebM = "audio/webm"
	MIMEOGG       = "audio/ogg"
	MIMEMP4       = "video/mp4"
)

// IsImage reports whether mime is one of the accepted raster types.
func IsImage(mime string) bool {
	switch mime {
	case MIMEPNG, MIMEJPEG, MIMEWebP, MIMEGIF:
		return true
	}
	return false
}

// SniffType returns the image or PDF type the magic bytes of head show,
// or "" (text and office files are checked by ValidateText / SniffFile).
func SniffType(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return MIMEPNG
	case bytes.HasPrefix(head, []byte{0xFF, 0xD8, 0xFF}):
		return MIMEJPEG
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return MIMEGIF
	case len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return MIMEWebP
	case bytes.HasPrefix(head, []byte("%PDF-")):
		return MIMEPDF
	}
	return ""
}

// MatchesMedia checks a recording's container signature against the declared
// type. MP4 and M4A can share ISO BMFF brands; this is a bounded header
// check, not a codec, track or duration validator. The native media reader
// validates the full file upstream. Audio/video are never served inline.
func MatchesMedia(head []byte, mime string) bool {
	switch mime {
	case MIMEWAV:
		return len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WAVE"))
	case MIMEMP3:
		// ID3 tag or an MPEG audio frame (non-reserved MPEG version and
		// layer, valid sample-rate and bitrate fields).
		return len(head) >= 10 && bytes.HasPrefix(head, []byte("ID3")) ||
			len(head) >= 4 && head[0] == 0xff && head[1]&0xe0 == 0xe0 &&
				head[1]&0x18 != 0x08 && head[1]&0x06 != 0 && head[2]&0xf0 != 0xf0 && head[2]&0x0c != 0x0c
	case MIMEM4A, MIMEMP4:
		// Require a complete ftyp box with a recognized audio/video
		// brand. Generic isom brands are shared by the two containers.
		if len(head) < 16 || string(head[4:8]) != "ftyp" {
			return false
		}
		size := int64(binary.BigEndian.Uint32(head[:4]))
		if size < 16 || size > int64(len(head)) || size%4 != 0 {
			return false
		}
		for i := int64(8); i+4 <= size; i += 4 {
			if i == 12 { // minor version, not a brand
				continue
			}
			switch string(head[i : i+4]) {
			case "isom", "iso2", "iso4", "iso5", "iso6", "mp41", "mp42", "avc1":
				return true
			case "M4A ":
				if mime == MIMEM4A {
					return true
				}
			}
		}
		return false
	case MIMEAudioWebM:
		return bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3}) && bytes.Contains(head[:min(len(head), 4096)], []byte("webm"))
	case MIMEOGG:
		return len(head) >= 27 && bytes.HasPrefix(head, []byte("OggS\x00"))
	}
	return false
}

// Pixel limits (docs/multimodal-design.md 3.1): the server never decodes
// pixels, it only reads the header.
const (
	MaxImageSide   = 8000
	MaxImagePixels = 25_000_000
)

var (
	// ErrBadImage: the header could not be read within the sniffed prefix.
	ErrBadImage = errors.New("could not read the image header")
	// ErrImageTooLarge: the image exceeds the pixel limits.
	ErrImageTooLarge = errors.New("the image is too large (max 8000 px per side and 25 megapixels)")
)

// ImageSize reads the dimensions from an image's first bytes and checks the
// pixel limits.
func ImageSize(head []byte) (w, h int, err error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(head))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0, ErrBadImage
	}
	if cfg.Width > MaxImageSide || cfg.Height > MaxImageSide || cfg.Width*cfg.Height > MaxImagePixels {
		return cfg.Width, cfg.Height, ErrImageTooLarge
	}
	return cfg.Width, cfg.Height, nil
}

// SanitizeFilename keeps the last path element of name without control
// characters or path separators, at most 200 bytes; empty becomes
// "file" + the extension for mime.
func SanitizeFilename(name, mime string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = path.Base(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r == utf8.RuneError, unicode.IsControl(r), r == '/', r == '"', unicode.Is(unicode.Bidi_Control, r):
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "." || out == ".." {
		out = ""
	}
	for len(out) > 200 {
		_, size := utf8.DecodeLastRuneInString(out)
		out = out[:len(out)-size]
	}
	if out == "" {
		out = "file" + Extension(mime)
	}
	return out
}
