//go:build live

// Live checks for share links (docs/share-links-design.md 3.3 [live 확인]):
// the exact input count used for guest reservations against the input the
// API bills, Files API images and PDFs in the count, the image constant,
// and server_tool_use accounting with a per-request max_uses. Skipped
// unless ANTHROPIC_API_KEY is set.
package anthropic

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"testing"
	"time"

	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

// streamUsage streams req and returns the final usage.
func streamUsage(t *testing.T, p *Provider, req provider.Request) provider.Usage {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	var u provider.Usage
	for ev := range ch {
		switch ev.Type {
		case provider.EventUsage:
			u = ev.Usage
		case provider.EventError:
			t.Fatal(ev.Err)
		}
	}
	return u
}

// TestLiveShareCountInputMatchesBilledInput: CountInput must not be below
// the input the request is billed (it is the guest's reservation).
func TestLiveShareCountInputMatchesBilledInput(t *testing.T) {
	p, model := liveProvider(t)
	req := provider.Request{Model: model, System: "You are terse.", MaxTokens: 64,
		Messages: []provider.Message{{Role: "user", Content: "Reply with the single word: ok"}}}
	n, err := p.CountInput(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	u := streamUsage(t, p, req)
	t.Logf("count_tokens %d, billed input %d, final=%v", n, u.InputTokens, u.Final)
	if !u.Final || !u.InputFinal {
		t.Errorf("usage not final: %+v", u)
	}
	if n < u.InputTokens {
		t.Errorf("the count (%d) is below the billed input (%d): reservations would be short", n, u.InputTokens)
	}
}

// TestLiveShareCountInputFilesAndImage: Files API references (an image of
// about 2000px and a PDF) are counted; the image cost stays below the
// reservation constant (share.ImageTokenBound = 3300).
func TestLiveShareCountInputFilesAndImage(t *testing.T) {
	p, model := liveProvider(t)
	img := image.NewRGBA(image.Rect(0, 0, 2000, 1500))
	for y := 0; y < 1500; y += 50 {
		for x := 0; x < 2000; x++ {
			img.Set(x, y, color.Black)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	files := providertest.NewFiles()
	a := files.Add("big", "big.png", "image/png", buf.Bytes())
	a.Width, a.Height = 2000, 1500
	doc := files.Add("doc", "doc.pdf", "application/pdf", providertest.TextPDF("The secret word is PELICAN."))
	base := provider.Request{Model: model, Files: files, MaxTokens: 32,
		Messages: []provider.Message{{Role: "user", Content: "ok?"}}}
	n0, err := p.CountInput(context.Background(), base)
	if err != nil {
		t.Fatal(err)
	}
	withImg := base
	withImg.Messages = []provider.Message{{Role: "user", Content: "ok?", Attachments: []provider.Attachment{a}}}
	n1, err := p.CountInput(context.Background(), withImg)
	if err != nil {
		t.Fatal(err)
	}
	withDoc := base
	withDoc.Messages = []provider.Message{{Role: "user", Content: "ok?", Attachments: []provider.Attachment{doc}}}
	n2, err := p.CountInput(context.Background(), withDoc)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("text %d, +2000x1500 image %d (%d), +1-page PDF %d (%d)", n0, n1, n1-n0, n2, n2-n0)
	if n1-n0 <= 0 || n2-n0 <= 0 {
		t.Error("Files API references are not counted")
	}
	if n1-n0 > 3300 {
		t.Errorf("an image costs %d tokens, above the reservation constant 3300", n1-n0)
	}
	billed := streamUsage(t, p, withImg)
	t.Logf("billed with image: %d", billed.InputTokens)
	if n1 < billed.InputTokens {
		t.Errorf("count %d below billed %d", n1, billed.InputTokens)
	}
	for _, id := range []string{"big", "doc"} {
		ref, _, _ := files.GetRef(id, provider.FileTargetAnthropic)
		_, _ = p.DeleteFile(context.Background(), ref, provider.Account(p.apiKey))
	}
}

// TestLiveShareServerToolUse: with a guest's per-request cap of one search
// and direct calls, usage.server_tool_use reports at most one search and
// the usage is final.
func TestLiveShareServerToolUse(t *testing.T) {
	p, model := liveProvider(t)
	u := streamUsage(t, p, provider.Request{Model: model, MaxTokens: 512, OutputBudget: 512,
		Tools:    provider.Tools{WebSearch: true, WebSearchMaxUses: 1, ForceDirect: true},
		Messages: []provider.Message{{Role: "user", Content: "Search the web once for today's date and answer in five words."}}})
	t.Logf("usage %+v", u)
	if u.WebSearches > 1 || !u.Final {
		t.Errorf("searches %d final %v", u.WebSearches, u.Final)
	}
}
