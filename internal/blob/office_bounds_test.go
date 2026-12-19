package blob

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"
)

// Regression tests from the review of the data/office attachments: crafted
// ZIPs that made archive/zip read (and allocate) far beyond the validated
// central directory, plus fuzz targets.

type countingRA struct {
	b     []byte
	n     atomic.Int64
	bytes atomic.Int64
}

func (c *countingRA) ReadAt(p []byte, off int64) (int, error) {
	c.n.Add(1)
	c.bytes.Add(int64(len(p)))
	return bytes.NewReader(c.b).ReadAt(p, off)
}

func eocd(total uint16, cs, co uint32, commentLen uint16) []byte {
	e := make([]byte, 22)
	binary.LittleEndian.PutUint32(e, 0x06054b50)
	binary.LittleEndian.PutUint16(e[8:], total)
	binary.LittleEndian.PutUint16(e[10:], total)
	binary.LittleEndian.PutUint32(e[12:], cs)
	binary.LittleEndian.PutUint32(e[16:], co)
	binary.LittleEndian.PutUint16(e[20:], commentLen)
	return e
}

func baseXLSX() []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("[Content_Types].xml")
	w.Write([]byte(`<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/></Types>`))
	w, _ = zw.Create("xl/workbook.xml")
	w.Write([]byte(`<workbook/>`))
	zw.Close()
	return buf.Bytes()
}

func cdHeader() []byte {
	h := make([]byte, 46)
	binary.LittleEndian.PutUint32(h, 0x02014b50)
	return h
}

// bounded runs ValidateOOXML and fails if it read or allocated more than
// the limits allow (directory 2 MiB + end-record window + read-ahead).
func bounded(t *testing.T, f []byte) (string, error) {
	t.Helper()
	ra := &countingRA{b: f}
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	got, err := ValidateOOXML(ra, int64(len(f)))
	runtime.ReadMemStats(&m1)
	if read := ra.bytes.Load(); read > 3<<20 {
		t.Errorf("read %d MiB of a %d MiB file", read>>20, len(f)>>20)
	}
	if alloc := m1.TotalAlloc - m0.TotalAlloc; alloc > ValidateMemory+(4<<20) {
		t.Errorf("allocated %d MiB", alloc>>20)
	}
	return got, err
}

func TestValidateOOXMLBoundedValid(t *testing.T) {
	if got, err := bounded(t, baseXLSX()); err != nil || got != MIMEXLSX {
		t.Fatalf("%q %v", got, err)
	}
	// A ZIP comment is fine.
	z := baseXLSX()
	binary.LittleEndian.PutUint16(z[len(z)-2:], 5)
	z = append(z, "hello"...)
	if got, err := bounded(t, z); err != nil || got != MIMEXLSX {
		t.Fatalf("with comment: %q %v", got, err)
	}
}

// PoC 1: a 32 MiB run of directory headers after the declared directory
// (the entry count matches modulo 65536).
func TestValidateOOXMLDirectoryOverrun(t *testing.T) {
	z := baseXLSX()
	e := z[len(z)-22:]
	cs := binary.LittleEndian.Uint32(e[12:])
	co := binary.LittleEndian.Uint32(e[16:])
	n := (32<<20 - int(co)) / 46
	n -= n % 65536
	f := append([]byte{}, z[:co+cs]...)
	f = append(f, bytes.Repeat(cdHeader(), n)...)
	f = append(f, eocd(2, cs, co, 0)...)
	if _, err := bounded(t, f); !errors.Is(err, ErrBadOffice) {
		t.Fatalf("overrun accepted: %v", err)
	}
}

// PoC 2: an end record inside the comment of another one (a parser that
// picks a different record sees a huge directory).
func TestValidateOOXMLEOCDMismatch(t *testing.T) {
	z := baseXLSX()
	e := z[len(z)-22:]
	cs := binary.LittleEndian.Uint32(e[12:])
	co := binary.LittleEndian.Uint32(e[16:])
	local, d1 := z[:co], z[co:co+cs]
	const reps = 30000
	d2 := bytes.Repeat(d1, reps)
	f := append([]byte{}, local...)
	f = append(f, d2...)
	f = append(f, 'J')
	d1Off := len(f)
	f = append(f, d1...)
	comment := append(eocd(2*reps%65536, uint32(len(d2)), uint32(len(local)), 0), 'x')
	f = append(f, eocd(2, cs, uint32(d1Off), uint16(len(comment)))...)
	f = append(f, comment...)
	if _, err := bounded(t, f); !errors.Is(err, ErrBadOffice) {
		t.Fatalf("mismatch accepted: %v", err)
	}
}

func FuzzValidateOOXML(f *testing.F) {
	f.Add(baseXLSX())
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := ValidateOOXML(bytes.NewReader(b), int64(len(b)))
		if err == nil && got == "" {
			t.Fatal("empty type without error")
		}
	})
}

func FuzzNormalizeText(f *testing.F) {
	f.Add([]byte("\xff\xfeA\x00=\xd8\x00\xdc"))
	f.Add([]byte("\xfe\xff\x00A"))
	f.Add([]byte("\xef\xbb\xbfhi"))
	f.Fuzz(func(t *testing.T, b []byte) {
		out, err := NormalizeText(b)
		if err != nil {
			return
		}
		if !utf8.Valid(out) || bytes.IndexByte(out, 0) >= 0 || len(out) == 0 || len(out) > len(b)*3/2 {
			t.Fatalf("bad output %q from %d bytes", out, len(b))
		}
	})
}

func FuzzCFB(f *testing.F) {
	f.Add(make([]byte, 512))
	f.Fuzz(func(t *testing.T, b []byte) { _ = SniffFile(b, MIMEXLS); _ = SniffFile(b, MIMEXLSX) })
}

// [Content_Types].xml built to make a generic XML decoder allocate a lot
// (deep nesting, many tokens, many attributes) stays within the budget.
func TestContentTypesAllocation(t *testing.T) {
	override := `<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`
	for name, body := range map[string]string{
		"nested":     strings.Repeat("<a>", 330_000) + override,
		"tokens":     strings.Repeat("<b/>", 250_000) + override,
		"attributes": "<Override " + strings.Repeat(`a="" `, 190_000) + `PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`,
		"overrides":  strings.Repeat(`<Override PartName="/x" ContentType="y"/>`, 25_000),
	} {
		t.Run(name, func(t *testing.T) {
			if len(body) > maxContentTypes {
				body = body[len(body)-maxContentTypes:]
			}
			var buf bytes.Buffer
			zw := zip.NewWriter(&buf)
			w, _ := zw.Create("[Content_Types].xml")
			w.Write([]byte(body))
			w, _ = zw.Create("xl/workbook.xml")
			w.Write([]byte("<workbook/>"))
			zw.Close()
			got, err := bounded(t, buf.Bytes())
			t.Logf("%q %v", got, err)
		})
	}
}
