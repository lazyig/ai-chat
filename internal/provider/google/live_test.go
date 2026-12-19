//go:build live

// Live smoke tests against the real Gemini API / Gemini Enterprise Agent
// Platform (formerly Vertex AI). They cost a few
// tokens. Run with `make test-live` (settings from the environment or .env).
// AI Studio runs when GEMINI_API_KEY is set; Agent Platform when
// AGENT_PLATFORM_API_KEY (express mode) or AGENT_PLATFORM_PROJECT (ADC
// credentials required) is set (VERTEX_* aliases accepted). LIVE_GEMINI_MODEL picks the model
// (default gemini-3.5-flash-lite, the cheapest).
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/genai"

	"ai-chat/internal/config"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/providertest"
)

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

func liveProviders(t *testing.T) map[string]*Provider {
	t.Helper()
	loadDotEnv(t)
	out := map[string]*Provider{}
	ctx := context.Background()
	if key := os.Getenv("GEMINI_API_KEY"); key != "" {
		p, err := NewAIStudio(ctx, key, Options{})
		if err != nil {
			t.Fatal(err)
		}
		out[p.ID()] = p
	}
	// Same settings and selection as the server (config.Load + setup).
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	auth, key, proj := cfg.AgentPlatformAuth, cfg.AgentPlatformAPIKey, cfg.AgentPlatformProject
	switch {
	case key != "" && auth != "adc":
		p, err := NewAgentPlatformExpress(ctx, key, Options{})
		if err != nil {
			t.Fatalf("agent platform express: %v", err)
		}
		out[p.ID()] = p
	case proj != "" && auth != "apikey":
		p, err := NewAgentPlatform(ctx, proj, cfg.AgentPlatformLocation, Options{})
		if err != nil {
			t.Fatalf("agent platform: %v", err)
		}
		out[p.ID()] = p
	}
	if len(out) == 0 {
		t.Skip("none of GEMINI_API_KEY, AGENT_PLATFORM_API_KEY, AGENT_PLATFORM_PROJECT is set")
	}
	return out
}

func liveModel() string {
	if m := os.Getenv("LIVE_GEMINI_MODEL"); m != "" {
		return m
	}
	return "gemini-3.5-flash-lite"
}

func TestLiveModels(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			if err := p.ModelCache().Refresh(context.Background()); err != nil {
				t.Fatal(err)
			}
			for _, m := range p.Models() {
				t.Logf("%s  %q", m.ID, m.Name)
			}
			t.Logf("recommended: %s", p.RecommendedModel())
		})
	}
}

func TestLiveStream(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			ch, err := p.Stream(ctx, provider.Request{
				Model:    liveModel(),
				System:   "Answer in one short sentence.",
				Messages: []provider.Message{{Role: "user", Content: "Say hello and name the color of the sky."}},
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
			if last.Type != provider.EventDone || text.Len() == 0 || usage.InputTokens == 0 {
				t.Fatalf("last %+v text %q usage %+v", last, text.String(), usage)
			}
		})
	}
}

func TestLiveCancel(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ch, err := p.Stream(ctx, provider.Request{
				Model:    liveModel(),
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
		})
	}
}

// TestLiveAgentPlatformStaticModels checks that every model in the express
// mode static list still answers (tiny request each; drop entries that 404).
func TestLiveAgentPlatformStaticModels(t *testing.T) {
	p, ok := liveProviders(t)[AgentPlatformID]
	if !ok {
		t.Skip("Agent Platform not configured")
	}
	for _, m := range AgentPlatformStaticModels {
		t.Run(m.ID, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			ch, err := p.Stream(ctx, provider.Request{
				Model:    m.ID,
				Messages: []provider.Message{{Role: "user", Content: "Reply with the single word: ok"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			var text strings.Builder
			var last provider.Event
			for ev := range ch {
				if ev.Type == provider.EventDelta {
					text.WriteString(ev.Text)
				}
				last = ev
			}
			switch {
			case ctx.Err() != nil:
				t.Fatalf("%s: no answer within 1 minute (got %q so far)", m.ID, text.String())
			case last.Type != provider.EventDone:
				t.Fatalf("%s: %v", m.ID, last.Err)
			}
			t.Logf("%s: %q", m.ID, text.String())
		})
	}
}

// TestLiveAttachments sends an image and a PDF (AI Studio: Files API with
// state polling; Agent Platform: inline) with thinking shown and an effort,
// and checks that the answer reads both.
func TestLiveAttachments(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			files := providertest.NewFiles()
			img := files.Add("img", "label.png", "image/png", providertest.LabelPNG("BLUE CAT 4729", 6))
			doc := files.Add("doc", "doc.pdf", "application/pdf", providertest.TextPDF("The secret word is PELICAN."))
			ch, err := p.Stream(ctx, provider.Request{
				Model: liveModel(), Files: files, ShowThinking: true, Effort: provider.EffortHigh,
				Messages: []provider.Message{{Role: "user", Attachments: []provider.Attachment{img, doc},
					Content: "What text is in the image, and what is the secret word in the PDF? Explain briefly how you read each."}},
			})
			if err != nil {
				t.Fatal(err)
			}
			r := providertest.Collect(ch)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			t.Logf("thinking %d chars, answer: %s", len(r.Thinking), provider.Truncate(r.Text, 300))
			t.Logf("calls: %v", files.CallLog())
			if !strings.Contains(r.Text, "4729") || !strings.Contains(strings.ToUpper(r.Text), "PELICAN") {
				t.Fatalf("answer does not read both attachments: %q", r.Text)
			}
			if !p.vertex {
				uri, name, ok := files.GetRef("img", provider.FileTargetGemini)
				if !ok || !strings.HasPrefix(name, "files/") || uri == "" {
					t.Fatalf("file ref not published: %q %q", uri, name)
				}
				// The cached URI is reused on the next request (no upload).
				n := len(files.CallLog())
				ch, err := p.Stream(ctx, provider.Request{Model: liveModel(), Files: files,
					Messages: []provider.Message{{Role: "user", Attachments: []provider.Attachment{img}, Content: "Which number is in the image? Just the number."}}})
				if err != nil {
					t.Fatal(err)
				}
				r := providertest.Collect(ch)
				if r.Err != nil || !strings.Contains(r.Text, "4729") {
					t.Fatalf("cached file: %v %q", r.Err, r.Text)
				}
				for _, c := range files.CallLog()[n:] {
					if strings.HasPrefix(c, "open") {
						t.Fatalf("cached file uploaded again: %v", files.CallLog()[n:])
					}
				}
				for _, a := range []string{"img", "doc"} {
					_, name, _ := files.GetRef(a, provider.FileTargetGemini)
					if skipped, err := p.DeleteFile(ctx, name, provider.Account(p.secret)); skipped || err != nil {
						t.Errorf("delete %s: skipped=%v err=%v", name, skipped, err)
					}
				}
			}
		})
	}
}

// TestLiveFileState records the state the Gemini API returns right after an
// upload (the adapter polls PROCESSING up to 15s).
func TestLiveFileState(t *testing.T) {
	p, ok := liveProviders(t)["google-aistudio"]
	if !ok {
		t.Skip("GEMINI_API_KEY not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, f := range []struct {
		mime, name string
		data       []byte
	}{
		{"image/png", "label.png", providertest.LabelPNG("BLUE CAT 4729", 6)},
		{"application/pdf", "doc.pdf", providertest.TextPDF("The secret word is PELICAN.")},
	} {
		up, err := p.client.Files.Upload(ctx, bytes.NewReader(f.data), &genai.UploadFileConfig{MIMEType: f.mime, DisplayName: f.name})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: state after upload %q, expires in %s", f.mime, up.State, time.Until(up.ExpirationTime).Round(time.Minute))
		if up.State == genai.FileStateProcessing {
			got, err := p.waitActive(ctx, up)
			t.Logf("  after polling: %q err=%v", got.State, err)
		}
		_, _ = p.client.Files.Delete(ctx, up.Name, nil)
	}
}

// TestLiveGrounding: Google Search grounding through the adapter (AI Studio
// and Agent Platform express): a sources part with redirect links, search
// queries and the Search Suggestions HTML, and citations inside the text.
func TestLiveGrounding(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			if !p.Caps(liveModel()).WebSearch {
				t.Skip("web search not offered")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			ch, err := p.Stream(ctx, provider.Request{Model: liveModel(), Tools: provider.Tools{WebSearch: true},
				Messages: []provider.Message{{Role: "user", Content: "Who won the most recent Nobel Prize in Physics? One sentence."}}})
			if err != nil {
				t.Fatal(err)
			}
			r := providertest.Collect(ch)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			var sources, cites map[string]any
			for _, e := range r.Events {
				if e.Type != provider.EventPartEnd {
					continue
				}
				m := map[string]any{}
				if err := json.Unmarshal(e.Part.Extra, &m); err != nil {
					t.Fatal(err)
				}
				switch e.Part.Type {
				case "sources":
					sources = m
				case "text":
					cites = m
				}
			}
			t.Logf("text %q", r.Text)
			if sources == nil {
				t.Fatal("no sources part (the model did not search?)")
			}
			web, _ := sources["web"].([]any)
			html, _ := sources[provider.SearchEntryPointKey].(string)
			t.Logf("sources %d queries %v entry point %d bytes cites %v", len(web), sources["search_queries"], len(html), cites["cites"])
			if len(web) == 0 || html == "" || sources["suggestion_ref"] == nil {
				t.Fatalf("sources %v", sources)
			}
		})
	}
}

// TestLiveCodeExecution checks the code execution tool on every configured
// backend (design 13.11): "compute 2**20 with code" yields a code part and
// its result; "plot a tiny chart" yields an inline image (EventFile); code
// execution together with google_search is accepted.
func TestLiveCodeExecution(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			if !p.Caps(liveModel()).CodeExecution {
				t.Skip("code execution not enabled for this backend")
			}
			run := func(t *testing.T, prompt string, tools provider.Tools) []provider.Event {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
				defer cancel()
				ch, err := p.Stream(ctx, provider.Request{Model: liveModel(), Tools: tools, Messages: []provider.Message{{Role: "user", Content: prompt}}})
				if err != nil {
					t.Fatal(err)
				}
				var evs []provider.Event
				for ev := range ch {
					if ev.Type == provider.EventError {
						t.Fatalf("stream error: %v", ev.Err)
					}
					evs = append(evs, ev)
				}
				return evs
			}
			count := func(evs []provider.Event, typ string) (n int) {
				for _, ev := range evs {
					if ev.Part != nil && ev.Part.Type == typ {
						n++
					}
					if typ == "file" && ev.Type == provider.EventFile {
						n++
					}
				}
				return n
			}
			t.Run("compute", func(t *testing.T) {
				evs := run(t, "Compute 2**20 with code. Reply with the number only.", provider.Tools{CodeExecution: true})
				if count(evs, "code") == 0 || count(evs, "code_result") == 0 {
					t.Fatalf("no code/code_result parts: %d events", len(evs))
				}
				for _, ev := range evs {
					if ev.Part != nil && ev.Part.Type == "code_result" {
						t.Logf("result: %s", ev.Part.Extra)
						if !bytes.Contains(ev.Part.Extra, []byte("1048576")) {
							t.Errorf("result without 1048576: %s", ev.Part.Extra)
						}
					}
				}
			})
			t.Run("plot", func(t *testing.T) {
				evs := run(t, "Plot a tiny line chart of y=x for x in 0..3 with matplotlib (small figure, dpi 50). No explanation.", provider.Tools{CodeExecution: true})
				for _, ev := range evs {
					if ev.Type == provider.EventFile {
						t.Logf("file: %s %s %d bytes", ev.File.Name, ev.File.MIME, len(ev.File.Data))
					}
				}
				if count(evs, "file") == 0 {
					t.Fatalf("no generated image")
				}
			})
			t.Run("with_search", func(t *testing.T) {
				evs := run(t, "Compute 3**7 with code.", provider.Tools{CodeExecution: true, WebSearch: true})
				t.Logf("code parts %d, results %d", count(evs, "code"), count(evs, "code_result"))
			})
		})
	}
}

// TestLiveDataFiles (docs 14): a CSV as a text/csv part without and with
// code execution (the sandbox gets it as input_file_0.csv), a JSON file as
// text/plain with code execution. Office files are not sent to Gemini
// (verified separately: code execution rejects their MIME types).
func TestLiveDataFiles(t *testing.T) {
	for id, p := range liveProviders(t) {
		t.Run(id, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			files := providertest.NewFiles()
			csv := files.Add("csv", "sales.csv", "text/csv", []byte("item,amount\napple,120\nbanana,340\ncherry,75\ndurian,1210\n"))
			js := files.Add("js", "data.json", "application/json", []byte(`{"values":[3,4,5]}`))
			run := func(t *testing.T, tools provider.Tools, prompt string, as ...provider.Attachment) providertest.Result {
				ch, err := p.Stream(ctx, provider.Request{Model: liveModel(), Files: files, Tools: tools,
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
				if r := run(t, provider.Tools{}, "What is the total of the amount column? Number only.", csv); !strings.Contains(strings.ReplaceAll(r.Text, ",", ""), "1745") {
					t.Fatalf("%q", r.Text)
				}
			})
			t.Run("csv_code", func(t *testing.T) {
				r := run(t, provider.Tools{CodeExecution: true}, "Use code to read the attached CSV file and sum column B (amount). Reply with the sum.", csv)
				if !strings.Contains(strings.ReplaceAll(r.Text, ",", ""), "1745") {
					t.Fatalf("%q", r.Text)
				}
			})
			t.Run("json_code", func(t *testing.T) {
				r := run(t, provider.Tools{CodeExecution: true}, "Use code to load the attached data.json file and print the sum of values.", js)
				if !strings.Contains(r.Text, "12") {
					t.Fatalf("%q", r.Text)
				}
			})
		})
	}
}
