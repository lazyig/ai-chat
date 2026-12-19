package blob

import (
	"bytes"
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
	MIMEPNG  = "image/png"
	MIMEJPEG = "image/jpeg"
	MIMEWebP = "image/webp"
	MIMEGIF  = "image/gif"
	MIMEPDF  = "application/pdf"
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
