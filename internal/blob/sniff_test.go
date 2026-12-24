package blob

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

// pngHeader is a PNG signature + IHDR for w x h (enough for DecodeConfig).
func pngHeader(w, h uint32) []byte {
	var b bytes.Buffer
	b.WriteString("\x89PNG\r\n\x1a\n")
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	_ = binary.Write(&b, binary.BigEndian, uint32(13))
	chunk := append([]byte("IHDR"), ihdr...)
	b.Write(chunk)
	_ = binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(chunk))
	return b.Bytes()
}

func TestSniffAndImageSize(t *testing.T) {
	var small bytes.Buffer
	_ = png.Encode(&small, image.NewRGBA(image.Rect(0, 0, 30, 20)))
	cases := map[string]string{
		string(small.Bytes()):         MIMEPNG,
		"\xFF\xD8\xFF\xE0rest":        MIMEJPEG,
		"GIF89a....":                  MIMEGIF,
		"RIFF\x00\x00\x00\x00WEBPVP8": MIMEWebP,
		"%PDF-1.7\n":                  MIMEPDF,
		"<svg>":                       "",
		"RIFF\x00\x00\x00\x00AVI ":    "",
	}
	for in, want := range cases {
		if got := SniffType([]byte(in)); got != want {
			t.Errorf("SniffType(%q) = %q, want %q", in[:min(len(in), 8)], got, want)
		}
	}
	if w, h, err := ImageSize(small.Bytes()); err != nil || w != 30 || h != 20 {
		t.Fatalf("size: %d %d %v", w, h, err)
	}
	if _, _, err := ImageSize(pngHeader(8001, 10)); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("8001px side: %v", err)
	}
	if _, _, err := ImageSize(pngHeader(6000, 5000)); !errors.Is(err, ErrImageTooLarge) {
		t.Fatalf("30 MP: %v", err)
	}
	if _, _, err := ImageSize(pngHeader(5000, 5000)); err != nil {
		t.Fatalf("25 MP: %v", err)
	}
	if _, _, err := ImageSize([]byte("\x89PNG\r\n\x1a\n")); !errors.Is(err, ErrBadImage) {
		t.Fatalf("truncated header: %v", err)
	}
}

func TestSanitizeFilename(t *testing.T) {
	cases := map[string]string{
		"photo.png":             "photo.png",
		"../../etc/passwd":      "passwd",
		`C:\Users\me\a"b.pdf`:   "ab.pdf",
		"bad\x00\x1fname\n.gif": "badname.gif",
		"\u202Egnp.exe":         "gnp.exe",
		"":                      "file.pdf",
		"..":                    "file.pdf",
		"사진 1.jpg":              "사진 1.jpg",
	}
	for in, want := range cases {
		if got := SanitizeFilename(in, MIMEPDF); got != want {
			t.Errorf("SanitizeFilename(%q) = %q, want %q", in, got, want)
		}
	}
	if got := SanitizeFilename(strings.Repeat("가", 100), MIMEPNG); len(got) > 200 {
		t.Errorf("not truncated: %d bytes", len(got))
	}
}

// jpegWithMetadata is a 1200x900 JPEG with 68 KB of APP1/APP2 segments
// before its frame header (EXIF thumbnail + ICC profile).
func jpegWithMetadata(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 1200, 900)), nil); err != nil {
		t.Fatal(err)
	}
	j := buf.Bytes()
	app := func(marker byte, n int) []byte {
		return append([]byte{0xFF, marker, byte((n + 2) >> 8), byte((n + 2) & 0xff)}, make([]byte, n)...)
	}
	out := append([]byte{}, j[:2]...)
	out = append(out, app(0xE1, 60000)...)
	out = append(out, app(0xE2, 8000)...)
	return append(out, j[2:]...)
}

func TestJPEGWithLargeMetadata(t *testing.T) {
	j := jpegWithMetadata(t)
	w, h, err := ImageSize(j[:min(len(j), 256<<10)])
	if err != nil || w != 1200 || h != 900 || SniffType(j) != MIMEJPEG {
		t.Fatalf("w=%d h=%d err=%v", w, h, err)
	}
}

func TestMatchesMedia(t *testing.T) {
	cases := []struct {
		name, mime, header string
		want               bool
	}{
		{"wav", MIMEWAV, "RIFF\x00\x00\x00\x00WAVE", true},
		{"mp3 frame", MIMEMP3, "\xff\xfb\x90\x00", true},
		{"mp3 id3", MIMEMP3, "ID3\x04\x00\x00\x00\x00\x00\x00", true},
		{"m4a", MIMEM4A, "\x00\x00\x00\x10ftypM4A \x00\x00\x00\x00", true},
		{"video", MIMEMP4, "\x00\x00\x00\x10ftypmp42\x00\x00\x00\x00", true},
		{"ogg", MIMEOGG, "OggS" + strings.Repeat("\x00", 23), true},
		{"webm", MIMEAudioWebM, "\x1a\x45\xdf\xa3webm", true},
		{"wrong media", MIMEWAV, "RIFF\x00\x00\x00\x00WEBP", false},
		{"wrong mp4 brand", MIMEMP4, "\x00\x00\x00\x10ftypheic\x00\x00\x00\x00", false},
		{"truncated mp4", MIMEMP4, "\x00\x00\x00\x20ftypmp42\x00\x00\x00\x00", false},
		{"html", MIMEMP3, "<html><script>", false},
		{"invalid mpeg", MIMEMP3, "\xff\xf9\xff\x00", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := MatchesMedia([]byte(tc.header), tc.mime); got != tc.want {
				t.Errorf("MatchesMedia = %v, want %v", got, tc.want)
			}
		})
	}
}
