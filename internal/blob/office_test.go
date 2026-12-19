package blob

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf16"
)

const ctSheet = `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
	`<Default Extension="xml" ContentType="application/xml"/>` +
	`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`

// zipOf builds a ZIP with the given entries (name, content), deflated.
func zipOf(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, e := range entries {
		w, err := zw.Create(e[0])
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(e[1]))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestValidateOOXML(t *testing.T) {
	ct := func(main string) string {
		return strings.Replace(ctSheet, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml", main, 1)
	}
	docx := strings.Replace(ct("application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"), "/xl/workbook.xml", "/word/document.xml", 1)
	pptx := strings.Replace(ct("application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"), "/xl/workbook.xml", "/ppt/presentation.xml", 1)
	bomb := strings.Repeat(" ", 3<<20) // 3 MiB of spaces deflate to a few KiB
	cases := []struct {
		name string
		zip  []byte
		want string
	}{
		{"xlsx", zipOf(t, [2]string{"[Content_Types].xml", ctSheet}, [2]string{"xl/workbook.xml", "<workbook/>"}), MIMEXLSX},
		{"docx", zipOf(t, [2]string{"[Content_Types].xml", docx}, [2]string{"word/document.xml", "<w/>"}), MIMEDOCX},
		{"pptx", zipOf(t, [2]string{"[Content_Types].xml", pptx}, [2]string{"ppt/presentation.xml", "<p/>"}), MIMEPPTX},
		{"part name case and percent-encoding", zipOf(t, [2]string{"[Content_Types].xml", strings.Replace(ctSheet, "/xl/workbook.xml", "/XL/work%62ook.XML", 1)}, [2]string{"xl/workbook.xml", "<workbook/>"}), MIMEXLSX},
		{"no content types", zipOf(t, [2]string{"xl/workbook.xml", "<workbook/>"}), ""},
		{"main part missing", zipOf(t, [2]string{"[Content_Types].xml", ctSheet}), ""},
		{"macro-enabled", zipOf(t, [2]string{"[Content_Types].xml", ct("application/vnd.ms-excel.sheet.macroEnabled.main+xml")}, [2]string{"xl/workbook.xml", "x"}), ""},
		{"content types bomb", zipOf(t, [2]string{"[Content_Types].xml", bomb + ctSheet}, [2]string{"xl/workbook.xml", "x"}), ""},
		{"not xml", zipOf(t, [2]string{"[Content_Types].xml", "<<<"}, [2]string{"xl/workbook.xml", "x"}), ""},
		{"not a zip", []byte(strings.Repeat("PK\x03\x04 no directory ", 10)), ""},
		{"truncated", zipOf(t, [2]string{"[Content_Types].xml", ctSheet}, [2]string{"xl/workbook.xml", "x"})[:60], ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ValidateOOXML(bytes.NewReader(c.zip), int64(len(c.zip)))
			if got != c.want || (c.want == "") != (err != nil) {
				t.Fatalf("got %q, %v; want %q", got, err, c.want)
			}
			if err != nil && !errors.Is(err, ErrBadOffice) {
				t.Fatalf("error %v is not ErrBadOffice", err)
			}
		})
	}
}

// A directory with too many entries is rejected from the end record alone.
func TestValidateOOXMLLimits(t *testing.T) {
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("[Content_Types].xml")
	w.Write([]byte(ctSheet))
	for i := range maxZipEntries + 1 {
		zw.CreateHeader(&zip.FileHeader{Name: fmt.Sprintf("f%d", i), Method: zip.Store})
	}
	zw.Close()
	data := b.Bytes()
	if _, err := ValidateOOXML(bytes.NewReader(data), int64(len(data))); !errors.Is(err, ErrBadOffice) {
		t.Fatalf("too many entries: %v", err)
	}
	// ZIP64 marker in the end record.
	data = zipOf(t, [2]string{"[Content_Types].xml", ctSheet}, [2]string{"xl/workbook.xml", "x"})
	z := bytes.Clone(data)
	binary.LittleEndian.PutUint32(z[len(z)-6:], 0xFFFFFFFF)
	if _, err := ValidateOOXML(bytes.NewReader(z), int64(len(z))); !errors.Is(err, ErrBadOffice) {
		t.Fatalf("zip64 marker: %v", err)
	}
	// The tail cache reads through a seeker as well.
	got, err := ValidateOOXML(&seekReaderAt{o: bytes.NewReader(data)}, int64(len(data)))
	if err != nil || got != MIMEXLSX {
		t.Fatalf("seekReaderAt: %q %v", got, err)
	}
}

func TestSniffFile(t *testing.T) {
	cfb := make([]byte, 512)
	copy(cfb, cfbMagic)
	binary.LittleEndian.PutUint16(cfb[26:], 3)
	binary.LittleEndian.PutUint16(cfb[28:], 0xFFFE)
	binary.LittleEndian.PutUint16(cfb[30:], 9)
	binary.LittleEndian.PutUint16(cfb[32:], 6)
	if err := SniffFile(cfb, MIMEXLS); err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(cfb)
	binary.LittleEndian.PutUint16(bad[30:], 12) // v3 with 4 KiB sectors
	for _, c := range []struct {
		head []byte
		mime string
		ok   bool
	}{
		{cfb, MIMEXLSX, false},
		{bad, MIMEXLS, false},
		{cfb[:100], MIMEXLS, false},
		{[]byte("PK\x03\x04rest"), MIMEXLSX, true},
		{[]byte("PK\x03\x04rest"), MIMEXLS, false},
		{[]byte("<html>PK\x03\x04"), MIMEDOCX, false},
		{[]byte("PK\x03\x04"), MIMEPDF, false},
	} {
		if err := SniffFile(c.head, c.mime); (err == nil) != c.ok {
			t.Errorf("SniffFile(%q…, %s) = %v", c.head[:min(8, len(c.head))], c.mime, err)
		}
	}
}

func TestNormalizeText(t *testing.T) {
	u16 := func(s string, be bool) []byte {
		out := []byte{0xFF, 0xFE}
		if be {
			out = []byte{0xFE, 0xFF}
		}
		for _, u := range utf16.Encode([]rune(s)) {
			if be {
				out = append(out, byte(u>>8), byte(u))
			} else {
				out = append(out, byte(u), byte(u>>8))
			}
		}
		return out
	}
	ok := []struct{ in, want string }{
		{"a,b\n1,2\n", "a,b\n1,2\n"},
		{"\xEF\xBB\xBF한글,b\r\n", "한글,b\r\n"},
		{string(u16("이름,값\n😀,1\n", false)), "이름,값\n😀,1\n"},
		{string(u16("x\ty\n", true)), "x\ty\n"},
	}
	for _, c := range ok {
		got, err := NormalizeText([]byte(c.in))
		if err != nil || string(got) != c.want {
			t.Errorf("NormalizeText(%q) = %q, %v", c.in, got, err)
		}
	}
	bad := []struct {
		in   []byte
		want error
	}{
		{[]byte("caf\xe9\n"), ErrTextEncoding},        // Latin-1
		{[]byte("\xc7\xd1\xb1\xdb"), ErrTextEncoding}, // CP949
		{[]byte("a\x00b"), ErrTextBinary},
		{[]byte("\xEF\xBB\xBF"), ErrTextEmpty},
		{[]byte{}, ErrTextEmpty},
		{[]byte{0xFF, 0xFE, 'a'}, ErrTextEncoding},                // odd length
		{[]byte{0xFF, 0xFE, 0x00, 0xD8, 'a', 0}, ErrTextEncoding}, // unpaired high surrogate
		{[]byte{0xFF, 0xFE, 0x00, 0xDC}, ErrTextEncoding},         // lone low surrogate
		{[]byte{0xFF, 0xFE, 'a', 0, 0, 0}, ErrTextBinary},         // UTF-16 NUL
		{[]byte("\x89PNG\r\n\x1a\n\x00\x00"), ErrTextBinary},
	}
	for _, c := range bad {
		if _, err := NormalizeText(c.in); !errors.Is(err, c.want) {
			t.Errorf("NormalizeText(%q) = %v, want %v", c.in, err, c.want)
		}
	}
}

func TestTypes(t *testing.T) {
	for _, c := range []struct{ mime, kind, ext string }{
		{"text/csv", KindText, ".csv"}, {MIMEXLSX, KindFile, ".xlsx"}, {MIMEPNG, KindImage, ".png"}, {MIMEPDF, KindPDF, ".pdf"},
		{"text/x-python", KindText, ".py"}, {"application/zip", "", ""}, {"image/svg+xml", "", ""},
	} {
		if KindOf(c.mime) != c.kind || Extension(c.mime) != c.ext {
			t.Errorf("%s: kind %q ext %q", c.mime, KindOf(c.mime), Extension(c.mime))
		}
	}
	if !HasExtension("Data.CSV", "text/csv") || HasExtension("x.txt", "text/csv") || !HasExtension("Dockerfile", MIMEText) {
		t.Error("HasExtension")
	}
	if HasExtension("png", MIMEPNG) || !HasExtension("x.PNG", MIMEPNG) || !HasExtension(".env", MIMEText) {
		t.Error("HasExtension without a dot")
	}
	seen := map[string]bool{}
	for _, ft := range fileTypes {
		for _, e := range ft.exts {
			if seen[e] {
				t.Errorf("extension %s listed twice", e)
			}
			seen[e] = true
		}
	}
}
