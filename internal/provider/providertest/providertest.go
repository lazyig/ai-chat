// Package providertest has test helpers for provider adapters: an
// in-memory FileSource and small attachment assets.
package providertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"sync"
	"time"

	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"

	"ai-chat/internal/blob"
	"ai-chat/internal/provider"
)

// Files is an in-memory provider.FileSource. It records the order of
// Acquire/Open calls (Calls) so tests can check that the budget is taken
// before anything is read.
type Files struct {
	mu       sync.Mutex
	Data     map[string][]byte
	refs     map[string]ref
	Calls    []string
	Acquired int64 // bytes currently held
	MaxHeld  int64
	// AcquireErr, if set, fails Acquire.
	AcquireErr error
}

type ref struct {
	account, ref, name string
	expires            time.Time
}

// NewFiles returns an empty source.
func NewFiles() *Files { return &Files{Data: map[string][]byte{}, refs: map[string]ref{}} }

// Add stores an attachment and returns its description.
func (f *Files) Add(id, name, mime string, data []byte) provider.Attachment {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Data[id] = data
	return provider.Attachment{ID: id, Name: name, MIME: mime, Size: int64(len(data)), Kind: blob.KindOf(mime)}
}

// SetRef pre-populates the provider file cache.
func (f *Files) SetRef(id, target, account, r, name string, expires time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refs[id+"|"+target] = ref{account: account, ref: r, name: name, expires: expires}
}

// GetRef returns a cached reference (tests).
func (f *Files) GetRef(id, target string) (r, name string, ok bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, ok := f.refs[id+"|"+target]
	return x.ref, x.name, ok
}

func (f *Files) call(s string) {
	f.mu.Lock()
	f.Calls = append(f.Calls, s)
	f.mu.Unlock()
}

// CallLog returns a copy of Calls.
func (f *Files) CallLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Calls...)
}

func (f *Files) Open(ctx context.Context, id string) (io.ReadCloser, error) {
	f.call("open " + id)
	f.mu.Lock()
	b, ok := f.Data[id]
	f.mu.Unlock()
	if !ok {
		return nil, errors.New("no such attachment")
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *Files) Ref(id, target, account string) (string, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, ok := f.refs[id+"|"+target]
	if !ok || x.account != account {
		return "", time.Time{}
	}
	return x.ref, x.expires
}

func (f *Files) PublishRef(ctx context.Context, id, target, account, r, name string, expires time.Time) error {
	f.call("publish " + id + " " + r)
	f.SetRef(id, target, account, r, name, expires)
	return nil
}

func (f *Files) Acquire(ctx context.Context, n int64) (func(), error) {
	f.call(fmt.Sprintf("acquire %d", n))
	if f.AcquireErr != nil {
		return nil, f.AcquireErr
	}
	f.mu.Lock()
	f.Acquired += n
	f.MaxHeld = max(f.MaxHeld, f.Acquired)
	f.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.Acquired -= n
			f.mu.Unlock()
		})
	}, nil
}

// Held returns the budget bytes currently held.
func (f *Files) Held() int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Acquired
}

// LabelPNG renders text as a PNG (large, legible pixel font).
func LabelPNG(text string, scale int) []byte {
	w, h := len(text)*7+20, 33
	small := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(small, small.Bounds(), &image.Uniform{color.RGBA{255, 255, 220, 255}}, image.Point{}, draw.Src)
	d := font.Drawer{Dst: small, Src: image.NewUniform(color.RGBA{20, 20, 160, 255}), Face: basicfont.Face7x13, Dot: fixed.P(10, 23)}
	d.DrawString(text)
	big := image.NewRGBA(image.Rect(0, 0, w*scale, h*scale))
	for y := range h * scale {
		for x := range w * scale {
			big.Set(x, y, small.At(x/scale, y/scale))
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, big)
	return b.Bytes()
}

// TextPDF is a one-page PDF showing text (Helvetica 24pt).
func TextPDF(text string) []byte {
	var b bytes.Buffer
	var offs []int
	obj := func(s string) { offs = append(offs, b.Len()); b.WriteString(s) }
	b.WriteString("%PDF-1.4\n")
	content := fmt.Sprintf("BT /F1 24 Tf 72 700 Td (%s) Tj ET", text)
	obj("1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n")
	obj("2 0 obj << /Type /Pages /Kids [3 0 R] /Count 1 >> endobj\n")
	obj("3 0 obj << /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >> endobj\n")
	obj(fmt.Sprintf("4 0 obj << /Length %d >> stream\n%s\nendstream endobj\n", len(content), content))
	obj("5 0 obj << /Type /Font /Subtype /Type1 /BaseFont /Helvetica >> endobj\n")
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer << /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, xref)
	return b.Bytes()
}

// Collect drains a stream: text, thinking, notices and the terminal event.
type Result struct {
	Text, Thinking string
	Notices        []provider.Notice
	Done           *provider.Event
	Err            error
	Events         []provider.Event
}

// Collect reads ch to the end.
func Collect(ch <-chan provider.Event) Result {
	var r Result
	for ev := range ch {
		r.Events = append(r.Events, ev)
		switch ev.Type {
		case provider.EventDelta:
			r.Text += ev.Text
		case provider.EventPartDelta:
			r.Thinking += ev.Text
		case provider.EventNotice:
			r.Notices = append(r.Notices, *ev.Notice)
		case provider.EventDone:
			e := ev
			r.Done = &e
		case provider.EventError:
			r.Err = ev.Err
		}
	}
	return r
}
