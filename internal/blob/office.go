package blob

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"
)

// Office files (docs 14.3). The server never extracts them: an OOXML file
// (xlsx/docx/pptx) is a ZIP whose [Content_Types].xml names the main part,
// and only the central directory and that one small part are read, with
// hard limits; an xls file is a Compound File Binary whose header is
// checked. The models' code reads the contents (inside the provider's
// sandbox), never the server.

// OOXML validation limits.
const (
	maxZipEntries      = 10_000
	maxCentralDir      = 2 << 20 // bytes of central directory
	maxContentTypes    = 1 << 20 // [Content_Types].xml, uncompressed
	maxContentTypesZip = 256 << 10
	eocdLen            = 22
	maxZipComment      = 0xFFFF
)

// ErrBadOffice: the file is not a valid file of its declared office type.
var ErrBadOffice = errors.New("the file content does not match its type")

var (
	zipMagic = []byte("PK\x03\x04")
	cfbMagic = []byte{0xD0, 0xCF, 0x11, 0xE0, 0xA1, 0xB1, 0x1A, 0xE1}
)

// SniffFile checks the first bytes of an office file against its declared
// type: OOXML types must start like a ZIP (their structure is checked by
// ValidateOOXML once stored), xls must have a valid CFB header.
func SniffFile(head []byte, mime string) error {
	switch mime {
	case MIMEXLSX, MIMEDOCX, MIMEPPTX:
		if !bytes.HasPrefix(head, zipMagic) {
			return ErrBadOffice
		}
		return nil
	case MIMEXLS:
		return checkCFB(head)
	}
	return ErrBadOffice
}

// checkCFB validates a Compound File Binary (OLE2) header: magic, byte
// order, version and sector sizes. It cannot tell an Excel workbook from a
// Word/PowerPoint 97 file without walking the sector chains; the model's
// code reports a wrong file (it never runs on the server).
func checkCFB(h []byte) error {
	if len(h) < 512 || !bytes.Equal(h[:8], cfbMagic) {
		return ErrBadOffice
	}
	major := binary.LittleEndian.Uint16(h[26:])
	order := binary.LittleEndian.Uint16(h[28:])
	shift := binary.LittleEndian.Uint16(h[30:])
	mini := binary.LittleEndian.Uint16(h[32:])
	if order != 0xFFFE || mini != 6 || !(major == 3 && shift == 9 || major == 4 && shift == 12) {
		return ErrBadOffice
	}
	return nil
}

// Main part content types of the accepted OOXML types (macro-enabled and
// template variants are not accepted).
var ooxmlMain = map[string]string{
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml":         MIMEXLSX,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml":   MIMEDOCX,
	"application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml": MIMEPPTX,
}

// ValidateMemory is the most memory ValidateOOXML holds at once (end-record
// window, directory, read-ahead, decompression), for the caller's budget.
const ValidateMemory = eocdLen + maxZipComment + 2*maxCentralDir + 2*readAhead + maxContentTypes + 1<<20

// ValidateOOXML reads a stored ZIP's central directory and
// [Content_Types].xml and returns the OOXML type its main part shows
// (MIMEXLSX, MIMEDOCX or MIMEPPTX). Bounded work: the end record must be
// in the last 64 KiB, the directory at most 2 MiB / 10,000 entries (no
// ZIP64, single disk), and only [Content_Types].xml is decompressed, at
// most 1 MiB of it (a decompression bomb stops there). The main part must
// exist in the directory. Nothing else is read.
func ValidateOOXML(r io.ReaderAt, size int64) (string, error) {
	cdOff, cdSize, err := endRecord(r, size)
	if err != nil {
		return "", err
	}
	// Serve the directory and end record from memory (one read), other
	// ranges through a small read-ahead: archive/zip reads in small chunks
	// and every read of a stored object is a ranged request.
	ra, err := newTailCache(r, size, cdOff)
	if err != nil {
		return "", err
	}
	zr, err := zip.NewReader(ra, size)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrBadOffice, err)
	}
	if len(zr.File) > maxZipEntries || cdSize == 0 {
		return "", ErrBadOffice
	}
	names := make(map[string]bool, len(zr.File))
	var ct *zip.File
	for _, f := range zr.File {
		names[partKey(f.Name)] = true
		if f.Name == "[Content_Types].xml" {
			ct = f
		}
	}
	if ct == nil || ct.UncompressedSize64 > maxContentTypes || ct.CompressedSize64 > maxContentTypesZip ||
		(ct.Method != zip.Store && ct.Method != zip.Deflate) {
		return "", ErrBadOffice
	}
	rc, err := ct.Open()
	if err != nil {
		return "", ErrBadOffice
	}
	defer rc.Close()
	// A minimal scan instead of encoding/xml: the generic decoder keeps a
	// stack entry per open element and allocates every attribute, so 1 MiB
	// of nested tags or attributes costs tens of MiB. The content types
	// part is flat (Types > Default/Override): read it whole (bounded),
	// drop comments, and look only at Override tags' two attributes.
	data, err := io.ReadAll(io.LimitReader(rc, maxContentTypes+1))
	if err != nil || len(data) > maxContentTypes {
		return "", ErrBadOffice
	}
	found, err := scanContentTypes(data, names)
	if err != nil {
		return "", err
	}
	if found == "" {
		return "", ErrBadOffice
	}
	return found, nil
}

var xmlEntities = strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&apos;", "'")

// maxOverrides caps the Override elements looked at (one per part at most).
const maxOverrides = maxZipEntries

// scanContentTypes finds the main part's OOXML type in [Content_Types].xml
// (data ≤ 1 MiB) with a hand scan (no per-token allocation): every
// Override tag whose ContentType is a main part type must name an existing
// part (names, see partKey), and all of them the same type. Comments are
// skipped; at most maxOverrides tags and 16 attributes per tag are read.
func scanContentTypes(data []byte, names map[string]bool) (string, error) {
	found := ""
	tags := 0
	for pos := 0; pos < len(data); {
		lt := bytes.IndexByte(data[pos:], '<')
		if lt < 0 {
			break
		}
		pos += lt
		if bytes.HasPrefix(data[pos:], []byte("<!--")) {
			end := bytes.Index(data[pos+4:], []byte("-->"))
			if end < 0 {
				break
			}
			pos += 4 + end + 3
			continue
		}
		gt := bytes.IndexByte(data[pos:], '>')
		if gt < 0 {
			break
		}
		tag := data[pos+1 : pos+gt]
		pos += gt + 1
		// Element name, with an optional namespace prefix.
		nameEnd := bytes.IndexAny(tag, " \t\r\n/")
		if nameEnd < 0 {
			nameEnd = len(tag)
		}
		name := tag[:nameEnd]
		if c := bytes.LastIndexByte(name, ':'); c >= 0 {
			name = name[c+1:]
		}
		if string(name) != "Override" {
			continue
		}
		if tags++; tags > maxOverrides {
			return "", ErrBadOffice
		}
		part, ctype := scanAttrs(tag[nameEnd:])
		mime, ok := ooxmlMain[strings.TrimSpace(ctype)]
		if !ok {
			continue
		}
		if found != "" && found != mime {
			return "", ErrBadOffice // two different main parts
		}
		if !names[partKey(part)] {
			return "", ErrBadOffice // the main part is missing
		}
		found = mime
	}
	return found, nil
}

// scanAttrs returns the PartName and ContentType attribute values of a tag
// body (entities decoded), reading at most 16 attributes.
func scanAttrs(b []byte) (part, ctype string) {
	for n := 0; n < 16; n++ {
		b = bytes.TrimLeft(b, " \t\r\n/")
		eq := bytes.IndexByte(b, '=')
		if eq <= 0 {
			return
		}
		key := bytes.TrimSpace(b[:eq])
		if c := bytes.LastIndexByte(key, ':'); c >= 0 {
			key = key[c+1:]
		}
		b = bytes.TrimLeft(b[eq+1:], " \t\r\n")
		if len(b) == 0 || (b[0] != '"' && b[0] != '\'') {
			return
		}
		end := bytes.IndexByte(b[1:], b[0])
		if end < 0 {
			return
		}
		v := b[1 : 1+end]
		b = b[end+2:]
		switch string(key) {
		case "PartName":
			part = xmlEntities.Replace(string(v))
		case "ContentType":
			ctype = xmlEntities.Replace(string(v))
		}
	}
	return
}

// partKey normalizes an OPC part name for comparison: part names are
// case-insensitive and may be percent-encoded (ECMA-376 part 2, 9.1.1).
func partKey(name string) string {
	if u, err := url.PathUnescape(name); err == nil {
		name = u
	}
	return strings.ToLower(strings.TrimPrefix(name, "/"))
}

// endRecord finds the ZIP end of central directory record and returns the
// directory's offset and size, rejecting ZIP64, multi-disk and oversized
// directories before anything else is read.
func endRecord(r io.ReaderAt, size int64) (cdOff, cdSize int64, err error) {
	if size < eocdLen {
		return 0, 0, ErrBadOffice
	}
	n := min(size, eocdLen+maxZipComment)
	tail := make([]byte, n)
	if _, err := r.ReadAt(tail, size-n); err != nil && err != io.EOF {
		return 0, 0, err
	}
	// archive/zip takes the last signature (scanning backward) whose
	// comment fits; use the same record, and require that its comment ends
	// exactly at the end of the file (nothing hidden after it, and no other
	// candidate inside the comment that a different parser might pick).
	for i := len(tail) - eocdLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(tail[i:]) != 0x06054b50 {
			continue
		}
		e := tail[i:]
		if int(binary.LittleEndian.Uint16(e[20:]))+eocdLen != len(e) {
			return 0, 0, ErrBadOffice
		}
		disk, cdDisk := binary.LittleEndian.Uint16(e[4:]), binary.LittleEndian.Uint16(e[6:])
		here, total := binary.LittleEndian.Uint16(e[8:]), binary.LittleEndian.Uint16(e[10:])
		cs, co := binary.LittleEndian.Uint32(e[12:]), binary.LittleEndian.Uint32(e[16:])
		if disk != 0 || cdDisk != 0 || here != total || total == 0xFFFF || cs == 0xFFFFFFFF || co == 0xFFFFFFFF {
			return 0, 0, ErrBadOffice // multi-disk or ZIP64
		}
		eocdAt := size - n + int64(i)
		// The directory must end exactly where the end record starts:
		// archive/zip reads directory records past the declared size (and
		// compares the count only modulo 65536), so nothing but the
		// validated directory may lie between them.
		if total == 0 || int(total) > maxZipEntries || int64(cs) > maxCentralDir || int64(co)+int64(cs) != eocdAt {
			return 0, 0, ErrBadOffice
		}
		return int64(co), int64(cs), checkDirectory(tail, n, size, int64(co), int64(cs), int(total), r)
	}
	return 0, 0, ErrBadOffice
}

// checkDirectory walks the central directory records: exactly total
// records (signature, 46-byte header and its variable fields) must fill
// exactly cs bytes, so archive/zip, which keeps reading records until one
// does not parse, sees exactly these. The directory is at most
// maxCentralDir bytes; it is read once (from the end-record window when it
// is already there).
func checkDirectory(tail []byte, n, size, co, cs int64, total int, r io.ReaderAt) error {
	var dir []byte
	if start := co - (size - n); start >= 0 {
		dir = tail[start : start+cs]
	} else {
		dir = make([]byte, cs)
		if _, err := r.ReadAt(dir, co); err != nil && err != io.EOF {
			return err
		}
	}
	off := 0
	for k := 0; k < total; k++ {
		if len(dir)-off < 46 || binary.LittleEndian.Uint32(dir[off:]) != 0x02014b50 {
			return ErrBadOffice
		}
		h := dir[off:]
		off += 46 + int(binary.LittleEndian.Uint16(h[28:])) + int(binary.LittleEndian.Uint16(h[30:])) + int(binary.LittleEndian.Uint16(h[32:]))
		if off > len(dir) {
			return ErrBadOffice
		}
	}
	if off != len(dir) {
		return ErrBadOffice
	}
	return nil
}

// tailCache is a ReaderAt holding [from, size) in memory and reading other
// ranges with a 64 KiB read-ahead.
type tailCache struct {
	r     io.ReaderAt
	from  int64
	tail  []byte
	mu    sync.Mutex
	chunk []byte
	at    int64
}

const readAhead = 64 << 10

func newTailCache(r io.ReaderAt, size, from int64) (*tailCache, error) {
	t := &tailCache{r: r, from: from, tail: make([]byte, size-from), at: -1}
	if _, err := r.ReadAt(t.tail, from); err != nil && err != io.EOF {
		return nil, err
	}
	return t, nil
}

func (t *tailCache) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	n := 0
	for n < len(p) {
		pos := off + int64(n)
		if pos >= t.from {
			k := pos - t.from
			if k >= int64(len(t.tail)) {
				return n, io.EOF
			}
			n += copy(p[n:], t.tail[k:])
			continue
		}
		t.mu.Lock()
		if t.at < 0 || pos < t.at || pos >= t.at+int64(len(t.chunk)) {
			want := min(int64(readAhead), t.from-pos)
			buf := make([]byte, want)
			m, err := t.r.ReadAt(buf, pos)
			if m == 0 {
				t.mu.Unlock()
				if err == nil {
					err = io.ErrUnexpectedEOF
				}
				return n, err
			}
			t.chunk, t.at = buf[:m], pos
		}
		n += copy(p[n:], t.chunk[pos-t.at:])
		t.mu.Unlock()
	}
	return n, nil
}

// ReaderAt adapts a stored object for ValidateOOXML: its own ReadAt when it
// has one (minio-go objects do), else Seek + Read.
func ReaderAt(o Object) io.ReaderAt {
	if ra, ok := o.(io.ReaderAt); ok {
		return ra
	}
	return &seekReaderAt{o: o}
}

type seekReaderAt struct {
	mu sync.Mutex
	o  io.ReadSeeker
}

func (s *seekReaderAt) ReadAt(p []byte, off int64) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.o.Seek(off, io.SeekStart); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(s.o, p)
	if err == io.ErrUnexpectedEOF {
		err = io.EOF
	}
	return n, err
}
