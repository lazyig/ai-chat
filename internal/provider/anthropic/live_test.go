//go:build live

// Live smoke tests against the real Anthropic API. They cost a few tokens.
// Run with `make test-live` (keys from the environment or .env); skipped
// unless ANTHROPIC_API_KEY is set. LIVE_ANTHROPIC_MODEL picks the model
// (default claude-haiku-5-5, the cheapest).
package anthropic

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ai-chat/internal/config"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

func liveProvider(t *testing.T) (*Provider, string) {
	t.Helper()
	loadDotEnv(t)
	key := os.Getenv("ANTHROPIC_API_KEY")
	if key == "" {
		t.Skip("ANTHROPIC_API_KEY not set")
	}
	model := os.Getenv("LIVE_ANTHROPIC_MODEL")
	if model == "" {
		model = "claude-haiku-5-5"
	}
	return New(Options{APIKey: key}), model
}

// loadDotEnv loads the repository's .env (existing env vars win).
func loadDotEnv(t *testing.T) {
	dir, _ := os.Getwd()
	for ; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			if err := config.LoadDotEnv(filepath.Join(dir, ".env")); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
}

func TestLiveModels(t *testing.T) {
	p, _ := liveProvider(t)
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	ms := p.Models()
	for _, m := range ms {
		t.Logf("%s  %q  max_tokens=%d", m.ID, m.Name, p.MaxTokensFor(m.ID, 0))
	}
	if len(ms) == 0 {
		t.Fatal("no models")
	}
}

func TestLiveStream(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{
		Model:     model,
		System:    "Answer in one short sentence.",
		Messages:  []provider.Message{{Role: "user", Content: "Say hello and name the color of the sky."}},
		MaxTokens: 2048,
	})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var last provider.Event
	var usage provider.Usage
	for ev := range ch {
		switch ev.Type {
		case provider.EventDelta:
			text.WriteString(ev.Text)
		case provider.EventUsage:
			usage = ev.Usage
		}
		last = ev
	}
	t.Logf("text=%q usage=%+v stop=%q", text.String(), usage, last.StopReason)
	if last.Type != provider.EventDone {
		t.Fatalf("last event = %+v", last)
	}
	if text.Len() == 0 || usage.InputTokens == 0 || usage.OutputTokens == 0 {
		t.Fatalf("text %q usage %+v", text.String(), usage)
	}
}

func TestLiveCancel(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{
		Model:    model,
		Messages: []provider.Message{{Role: "user", Content: "Count from 1 to 500, one number per line."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for ev := range ch {
		if ev.Type == provider.EventDelta {
			break
		}
		if ev.Type == provider.EventError {
			t.Fatal(ev.Err)
		}
	}
	cancel()
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stream did not stop after cancel")
	}
}

func TestLiveInvalidKey(t *testing.T) {
	_, model := liveProvider(t)
	p := New(Options{APIKey: "sk-ant-invalid-key-for-test"})
	ch, _ := p.Stream(context.Background(), provider.Request{Model: model, Messages: []provider.Message{{Role: "user", Content: "hi"}}})
	var last provider.Event
	for ev := range ch {
		last = ev
	}
	if last.Type != provider.EventError || !strings.Contains(last.Err.Error(), "invalid API key") {
		t.Fatalf("last = %+v", last)
	}
	t.Logf("error: %v", last.Err)
}

// TestLiveAttachments uploads an image and a PDF to the Files API, sends
// them as file blocks with summarized thinking and effort low, checks the
// answer reads both, re-uses the cached file ids, then deletes the files.
func TestLiveAttachments(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	files := providertest.NewFiles()
	img := files.Add("img", "label.png", "image/png", providertest.LabelPNG("BLUE CAT 4729", 6))
	doc := files.Add("doc", "doc.pdf", "application/pdf", providertest.TextPDF("The secret word is PELICAN."))
	ch, err := p.Stream(ctx, provider.Request{
		Model: model, Files: files, ShowThinking: true, Effort: provider.EffortLow,
		Messages: []provider.Message{{Role: "user", Attachments: []provider.Attachment{img, doc},
			Content: "What text is in the image, and what is the secret word in the PDF? Think it through, then answer in one line."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	t.Logf("thinking %d chars: %s", len(r.Thinking), provider.Truncate(r.Thinking, 200))
	t.Logf("answer: %s", r.Text)
	if !strings.Contains(r.Text, "4729") || !strings.Contains(strings.ToUpper(r.Text), "PELICAN") {
		t.Fatalf("answer does not read both attachments: %q", r.Text)
	}
	if r.Thinking == "" {
		t.Error("no summarized thinking received")
	}
	n := len(files.CallLog())
	ch, err = p.Stream(ctx, provider.Request{Model: model, Files: files,
		Messages: []provider.Message{{Role: "user", Attachments: []provider.Attachment{img}, Content: "Which number is in the image? Just the number."}}})
	if err != nil {
		t.Fatal(err)
	}
	r = providertest.Collect(ch)
	if r.Err != nil || !strings.Contains(r.Text, "4729") {
		t.Fatalf("cached file: %v %q", r.Err, r.Text)
	}
	for _, c := range files.CallLog()[n:] {
		if strings.HasPrefix(c, "open") {
			t.Fatalf("cached file uploaded again: %v", files.CallLog()[n:])
		}
	}
	for _, a := range []string{"img", "doc"} {
		id, _, _ := files.GetRef(a, provider.FileTargetAnthropic)
		if skipped, err := p.DeleteFile(ctx, id, provider.Account(p.apiKey)); skipped || err != nil {
			t.Errorf("delete %s: skipped=%v err=%v", id, skipped, err)
		}
	}
}

// TestLiveEffortAndOmitted: effort low and display "omitted" (thinking
// not shown) with block_binding drop_block are accepted on a multi-turn
// request.
func TestLiveEffortAndOmitted(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{Model: model, System: "Answer tersely.", Effort: provider.EffortLow,
		Messages: []provider.Message{{Role: "user", Content: "Say ok."}, {Role: "assistant", Content: "ok"}, {Role: "user", Content: "Say ok again."}}})
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Thinking != "" || r.Text == "" {
		t.Fatalf("err=%v thinking=%q text=%q", r.Err, r.Thinking, r.Text)
	}
}

// TestLiveWebSearch (Phase B1 [live 확인]):
//   - dynamic filtering: the Models API capabilities.code_execution flag of
//     the model, and which tool variant was accepted (a fallback to
//     web_search_20250305 shows as a tools_effective notice);
//   - max_uses 1 is honoured (WebSearchMaxUses: 1);
//   - the raw frames of the answer are accepted when re-sent on the next
//     turn (response-only fields in the re-sent blocks), with web search on.
func TestLiveWebSearch(t *testing.T) {
	_, model := liveProvider(t)
	p := New(Options{APIKey: os.Getenv("ANTHROPIC_API_KEY"), WebSearchMaxUses: 1})
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Logf("models API: %v (static capabilities)", err)
	}
	caps := p.Caps(model)
	t.Logf("%s: web_search=%v dynamic(capabilities.code_execution)=%v web_fetch=%v", model, caps.WebSearch, caps.WebSearchDynamic, caps.WebFetch)
	if !caps.WebSearch {
		t.Skip("no web search on this model")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	turn := func(msgs []provider.Message, fetch bool) providertest.Result {
		ch, err := p.Stream(ctx, provider.Request{Model: model, Tools: provider.Tools{WebSearch: true, WebFetch: fetch}, Messages: msgs})
		if err != nil {
			t.Fatal(err)
		}
		r := providertest.Collect(ch)
		for _, n := range r.Notices {
			t.Logf("notice %s %v", n.Kind, n.Detail)
		}
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		return r
	}
	q := []provider.Message{{Role: "user", Content: "Search the web: who won the most recent Nobel Prize in Physics? One sentence."}}
	r := turn(q, false)
	calls, sources := 0, 0
	for _, e := range r.Events {
		if e.Type == provider.EventPartStart && e.Part.Type == "tool_call" {
			calls++
		}
		if e.Type == provider.EventPartEnd && e.Part.Type == "sources" {
			sources++
		}
	}
	t.Logf("text %q; tool calls %d; source updates %d; stop %q; raw %d bytes", r.Text, calls, sources, r.Done.StopReason, len(r.Done.Raw))
	if calls == 0 || calls > 1 || r.Done.Raw == nil {
		t.Fatalf("expected exactly one search (max_uses 1) and raw frames; got %d calls, raw %v", calls, r.Done.Raw != nil)
	}
	// Second turn: the frames are re-sent verbatim.
	msgs := append(q, provider.Message{Role: "assistant", Content: r.Text, Raw: r.Done.Raw},
		provider.Message{Role: "user", Content: "Fetch https://www.nobelprize.org/ and tell me its page title in a few words."})
	r2 := turn(msgs, caps.WebFetch)
	t.Logf("turn 2 (raw re-sent, web fetch %v): %q", caps.WebFetch, r2.Text)
}

// TestLiveCodeExecution (design 13.11): code_execution_20260521 with a
// matplotlib PNG -> code / code_result parts and an output file that
// FetchFile downloads; a second turn re-sends the raw frames in the same
// container; code execution declared next to (direct) web search.
func TestLiveCodeExecution(t *testing.T) {
	p, model := liveProvider(t)
	if err := p.ModelCache().Refresh(context.Background()); err != nil {
		t.Logf("model listing: %v (static caps)", err)
	}
	caps := p.Caps(model)
	t.Logf("caps: code_execution=%v web_search=%v dynamic=%v", caps.CodeExecution, caps.WebSearch, caps.WebSearchDynamic)
	if !caps.CodeExecution {
		t.Skip("model without code execution")
	}
	run := func(req provider.Request) providertest.Result {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		ch, err := p.Stream(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		r := providertest.Collect(ch)
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		return r
	}
	q := "Use code to compute 2**20 and save a tiny matplotlib line chart (figsize 1x1, dpi 40) as /tmp/outputs/plot.png. Reply with the number."
	req := provider.Request{Model: model, MaxTokens: 4096, Tools: provider.Tools{CodeExecution: true},
		Messages: []provider.Message{{Role: "user", Content: q}}}
	r := run(req)
	var codes, results int
	var fileIDs []string
	var raw []byte
	for _, ev := range r.Events {
		switch {
		case ev.Part != nil && ev.Part.Type == "code" && ev.Type == provider.EventPartStart:
			codes++
		case ev.Part != nil && ev.Part.Type == "code_result":
			results++
			t.Logf("result: %s", provider.Truncate(string(ev.Part.Extra), 300))
		case ev.Type == provider.EventFile:
			fileIDs = append(fileIDs, ev.File.ProviderFile)
		case ev.Type == provider.EventDone:
			raw = ev.Raw
		}
	}
	t.Logf("text=%q codes=%d results=%d files=%v", r.Text, codes, results, fileIDs)
	if codes == 0 || results == 0 {
		t.Fatal("no code execution parts")
	}
	for _, id := range fileIDs {
		body, meta, err := p.FetchFile(context.Background(), id)
		if err != nil {
			t.Fatalf("fetch %s: %v", id, err)
		}
		body.Close()
		t.Logf("file %s: %s %s %d bytes", id, meta.Name, meta.MIME, meta.Size)
	}
	container := p.ReusableContainer(raw)
	t.Logf("container %q", container)
	// Turn 2: raw frames re-sent, same container.
	req2 := provider.Request{Model: model, MaxTokens: 2048, Tools: provider.Tools{CodeExecution: true, WebSearch: true}, Container: container,
		Messages: []provider.Message{{Role: "user", Content: q}, {Role: "assistant", Content: r.Text, Raw: raw},
			{Role: "user", Content: "List /tmp/outputs with code. One line answer."}}}
	r2 := run(req2)
	t.Logf("turn 2: %q", r2.Text)
}

// TestLiveDataFiles (docs 14): a CSV as a text document (Files API,
// text/plain) without code execution; with code execution the CSV and an
// xlsx in the container (container_upload) — "sum column B" must give
// 1745 from both. Run once the key works:
// LIVE_ANTHROPIC_MODEL=claude-haiku-5-5 make test-live (TestLiveDataFiles).
func TestLiveDataFiles(t *testing.T) {
	p, model := liveProvider(t)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	files := providertest.NewFiles()
	csv := files.Add("csv", "sales.csv", "text/csv", []byte("item,amount\napple,120\nbanana,340\ncherry,75\ndurian,1210\n"))
	xlsx := files.Add("xlsx", "sales.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		providertest.XLSX([][]any{{"item", "amount"}, {"apple", 120}, {"banana", 340}, {"cherry", 75}, {"durian", 1210}}))
	run := func(t *testing.T, tools provider.Tools, prompt string, as ...provider.Attachment) providertest.Result {
		ch, err := p.Stream(ctx, provider.Request{Model: model, Files: files, Tools: tools,
			Messages: []provider.Message{{Role: "user", Content: prompt, Attachments: as}}})
		if err != nil {
			t.Fatal(err)
		}
		r := providertest.Collect(ch)
		if r.Err != nil {
			t.Fatal(r.Err)
		}
		t.Logf("answer: %s", provider.Truncate(r.Text, 300))
		return r
	}
	t.Run("csv_document", func(t *testing.T) {
		if r := run(t, provider.Tools{}, "What is the total of the amount column? Number only.", csv); !strings.Contains(r.Text, "1745") {
			t.Fatalf("%q", r.Text)
		}
	})
	c, x := csv, xlsx
	c.Container = true
	x.Container, x.ContainerOnly = true, true
	t.Run("container", func(t *testing.T) {
		r := run(t, provider.Tools{CodeExecution: true}, "Use code to sum column B (amount) of sales.xlsx and of sales.csv. Reply with both sums.", c, x)
		if !strings.Contains(r.Text, "1745") {
			t.Fatalf("%q", r.Text)
		}
	})
	for _, a := range []string{"csv", "xlsx"} {
		if id, _, ok := files.GetRef(a, provider.FileTargetAnthropic); ok {
			_, _ = p.DeleteFile(ctx, id, provider.Account(p.apiKey))
		}
	}
}

// TestLiveFast: speed "fast" on claude-opus-5-5 (GA, no beta header) is
// accepted end to end. LIVE_ANTHROPIC_FAST_MODEL overrides the model.
func TestLiveFast(t *testing.T) {
	p, _ := liveProvider(t)
	model := os.Getenv("LIVE_ANTHROPIC_FAST_MODEL")
	if model == "" {
		model = "claude-opus-5-5"
	}
	if !supportsFast(model) {
		t.Fatalf("supportsFast(%q) = false", model)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ch, err := p.Stream(ctx, provider.Request{Model: model, System: "Answer tersely.", Effort: provider.EffortLow, Fast: true,
		Messages: []provider.Message{{Role: "user", Content: "Say ok."}}})
	if err != nil {
		t.Fatal(err)
	}
	r := providertest.Collect(ch)
	if r.Err != nil || r.Text == "" {
		t.Fatalf("err=%v text=%q", r.Err, r.Text)
	}
}
