package blob

import (
	"bytes"
	"errors"
	"unicode/utf16"
	"unicode/utf8"
)

// Text validation errors (text attachments, docs 14.2).
var (
	ErrTextEncoding = errors.New("the file is not UTF-8 text (save it as UTF-8, or UTF-16 with a byte order mark)")
	ErrTextBinary   = errors.New("the file contains NUL bytes (binary data, not text)")
	ErrTextEmpty    = errors.New("the file is empty")
)

var (
	bomUTF8    = []byte{0xEF, 0xBB, 0xBF}
	bomUTF16LE = []byte{0xFF, 0xFE}
	bomUTF16BE = []byte{0xFE, 0xFF}
)

// NormalizeText checks that b is text and returns it as UTF-8 without a
// byte order mark: valid UTF-8 (a UTF-8 BOM is dropped), or UTF-16 with a
// BOM (converted; unpaired surrogates are rejected). Text with NUL bytes is
// binary and rejected, as are other encodings (Latin-1, CP949, …): they
// cannot be told apart from binary data reliably, and models need UTF-8.
// Line endings are kept. The result may alias b.
func NormalizeText(b []byte) ([]byte, error) {
	switch {
	case bytes.HasPrefix(b, bomUTF8):
		b = b[len(bomUTF8):]
	case bytes.HasPrefix(b, bomUTF16LE), bytes.HasPrefix(b, bomUTF16BE):
		var err error
		if b, err = fromUTF16(b[2:], b[0] == 0xFE); err != nil {
			return nil, err
		}
	}
	if len(b) == 0 {
		return nil, ErrTextEmpty
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return nil, ErrTextBinary
	}
	if !utf8.Valid(b) {
		return nil, ErrTextEncoding
	}
	return b, nil
}

// fromUTF16 converts UTF-16 (without its BOM) to UTF-8.
func fromUTF16(b []byte, bigEndian bool) ([]byte, error) {
	if len(b)%2 != 0 {
		return nil, ErrTextEncoding
	}
	out := make([]byte, 0, len(b)+len(b)/2)
	for i := 0; i < len(b); i += 2 {
		u := rune(b[i]) | rune(b[i+1])<<8
		if bigEndian {
			u = rune(b[i])<<8 | rune(b[i+1])
		}
		r := u
		switch {
		case utf16.IsSurrogate(u):
			if u >= 0xDC00 || i+3 >= len(b) {
				return nil, ErrTextEncoding // a low surrogate first, or a high one at the end
			}
			lo := rune(b[i+2]) | rune(b[i+3])<<8
			if bigEndian {
				lo = rune(b[i+2])<<8 | rune(b[i+3])
			}
			if r = utf16.DecodeRune(u, lo); r == utf8.RuneError {
				return nil, ErrTextEncoding
			}
			i += 2
		case u == 0:
			return nil, ErrTextBinary
		}
		out = utf8.AppendRune(out, r)
	}
	return out, nil
}
