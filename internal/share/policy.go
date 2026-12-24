// Package share holds the domain rules of public share links
// (docs/share-links-design.md): the policy model and its validation, link
// tokens, quota arithmetic (reservation and settlement) and the guest tool
// enforceability table. It depends only on provider (capabilities, effort
// levels); storage (db) and HTTP (api) build on it.
package share

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"ai-chat/internal/provider"
)

// Policy is the v1 share policy (design 2.1). A link stores a normalized
// snapshot; templates store the same shape.
type Policy struct {
	V            int      `json:"v"`
	Limits       Limits   `json:"limits"`
	Models       Models   `json:"models"`
	Features     Features `json:"features"`
	SystemPrompt string   `json:"system_prompt"`
	Welcome      string   `json:"welcome"`
}

// Limits are the policy's quotas.
type Limits struct {
	Link        LinkLimits    `json:"link"`
	Session     SessionLimits `json:"session"`
	Turn        TurnLimits    `json:"turn"`
	Rate        RateLimits    `json:"rate"`
	Concurrency Concurrency   `json:"concurrency"`
}

// LinkLimits are the link's hard caps: all required and finite.
type LinkLimits struct {
	Turns         int64 `json:"turns"`
	InputTokens   int64 `json:"input_tokens"`
	OutputTokens  int64 `json:"output_tokens"`
	WebSearches   int64 `json:"web_searches"`
	WebFetches    int64 `json:"web_fetches"`
	CodeExecTurns int64 `json:"code_exec_turns"`
	Sessions      int64 `json:"sessions"`
	AttachBytes   int64 `json:"attach_bytes"`
	// Credits is the optional credit cap (design 2.6; nil = none).
	Credits *Credits `json:"credits"`
}

// SessionLimits are per guest session; nil = only the link limit applies.
type SessionLimits struct {
	Turns         *int64 `json:"turns"`
	InputTokens   *int64 `json:"input_tokens"`
	OutputTokens  *int64 `json:"output_tokens"`
	WebSearches   *int64 `json:"web_searches"`
	WebFetches    *int64 `json:"web_fetches"`
	CodeExecTurns *int64 `json:"code_exec_turns"`
	Conversations *int64 `json:"conversations"`
	// Credits: optional per-session credit cap (nil = link only).
	Credits *Credits `json:"credits"`
}

// TurnLimits bound one turn.
type TurnLimits struct {
	MaxOutputTokens  int64 `json:"max_output_tokens"`
	MaxInputTokens   int64 `json:"max_input_tokens"`
	MaxMessageChars  int64 `json:"max_message_chars"`
	MaxWebSearches   int64 `json:"max_web_searches"`
	MaxWebFetches    int64 `json:"max_web_fetches"`
	MaxContinuations int64 `json:"max_continuations"`
	// MaxCredits: optional cap of one turn's credits (nil = none).
	MaxCredits *Credits `json:"max_credits"`
}

// RateLimits are turn start rates; nil = none.
type RateLimits struct {
	SessionTurnsPerMinute *int64 `json:"session_turns_per_minute"`
	SessionTurnsPerHour   *int64 `json:"session_turns_per_hour"`
	LinkTurnsPerMinute    *int64 `json:"link_turns_per_minute"`
}

// Concurrency caps the live streams of a session and of the link.
type Concurrency struct {
	SessionStreams int64 `json:"session_streams"`
	LinkStreams    int64 `json:"link_streams"`
}

// ModelRef names a model of a provider.
type ModelRef struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// Models are the models guests may use.
type Models struct {
	Allowed        []ModelRef `json:"allowed"`
	Default        ModelRef   `json:"default"`
	GuestCanChoose bool       `json:"guest_can_choose"`
}

// Features are the guest features (each still subject to the model's
// capabilities and guest enforceability, design 2.4).
type Features struct {
	Attachments              bool     `json:"attachments"`
	AttachmentTypes          []string `json:"attachment_types"`
	MaxAttachmentsPerMessage int64    `json:"max_attachments_per_message"`
	WebSearch                bool     `json:"web_search"`
	WebFetch                 bool     `json:"web_fetch"`
	CodeExecution            bool     `json:"code_execution"`
	ShowThinking             bool     `json:"show_thinking"`
	MaxEffort                string   `json:"max_effort"`
	Fast                     bool     `json:"fast"` // fast mode (premium price); absent = false
	Regenerate               bool     `json:"regenerate"`
	Edit                     bool     `json:"edit"`
	DeleteConversations      bool     `json:"delete_conversations"`
}

// Attachment type groups of features.attachment_types.
const (
	AttachImage  = "image"
	AttachPDF    = "pdf"
	AttachText   = "text"
	AttachOffice = "office"
)

// AttachmentTypes lists the valid attachment type groups.
var AttachmentTypes = []string{AttachImage, AttachPDF, AttachText, AttachOffice}

// Allows reports whether model ref is in the allowed list.
func (m Models) Allows(provider, model string) bool {
	return slices.Contains(m.Allowed, ModelRef{Provider: provider, Model: model})
}

// AllowsAttachment reports whether the attachment type group is allowed
// (attachments on and the group listed).
func (f Features) AllowsAttachment(group string) bool {
	return f.Attachments && slices.Contains(f.AttachmentTypes, group)
}

// i64 returns a pointer (policy literals).
func i64(v int64) *int64 { return &v }

// DefaultPolicy is the form default (design 2.1) with the given model as the
// only allowed one (the server's DEFAULT_MODEL).
func DefaultPolicy(providerID, model string) Policy {
	ref := ModelRef{Provider: providerID, Model: model}
	return Policy{
		V: 1,
		Limits: Limits{
			Link: LinkLimits{Turns: 200, InputTokens: 5_000_000, OutputTokens: 300_000, WebSearches: 50, WebFetches: 30,
				CodeExecTurns: 30, Sessions: 20, AttachBytes: 100 << 20},
			Session: SessionLimits{Turns: i64(40), InputTokens: i64(1_000_000), OutputTokens: i64(60_000), WebSearches: i64(15),
				WebFetches: i64(10), CodeExecTurns: i64(10), Conversations: i64(10)},
			Turn: TurnLimits{MaxOutputTokens: 4096, MaxInputTokens: 50_000, MaxMessageChars: 20_000, MaxWebSearches: 3,
				MaxWebFetches: 2, MaxContinuations: 3},
			Rate:        RateLimits{SessionTurnsPerMinute: i64(4), SessionTurnsPerHour: i64(40), LinkTurnsPerMinute: i64(20)},
			Concurrency: Concurrency{SessionStreams: 1, LinkStreams: 2},
		},
		Models: Models{Allowed: []ModelRef{ref}, Default: ref, GuestCanChoose: true},
		Features: Features{Attachments: true, AttachmentTypes: slices.Clone(AttachmentTypes), MaxAttachmentsPerMessage: 5,
			WebSearch: true, WebFetch: true, CodeExecution: true, ShowThinking: true, MaxEffort: provider.EffortHigh,
			Regenerate: true, Edit: true, DeleteConversations: true},
	}
}

// Env is what validation needs from the running server.
type Env struct {
	// ProviderEnabled reports whether a provider is registered.
	ProviderEnabled func(id string) bool
	// HasModel reports whether the provider lists the model (live registry).
	HasModel func(providerID, model string) bool
	// Caps returns a model's capabilities (zero if unknown).
	Caps func(providerID, model string) provider.Capabilities
	// OutputLimit returns a model's output token limit (0 = unknown).
	OutputLimit func(providerID, model string) int64

	AttachmentsEnabled bool
	ShareAttachQuota   int64 // SHARE_ATTACH_QUOTA_BYTES
	WebSearchMaxUses   int64
	WebFetchMaxUses    int64
	PauseTurnMax       int64
	MaxStreams         int64 // SHARE_MAX_CONCURRENT_STREAMS
	MaxPerMessage      int64 // ATTACH_MAX_PER_MESSAGE
	// Weights is the current credit weight table (nil: no credit
	// warnings).
	Weights *WeightTable
	// HasCounter reports whether a provider counts input exactly (nil:
	// unknown, no warning).
	HasCounter func(providerID string) bool
}

// FieldError is one validation error at a JSON path.
type FieldError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// ValidationError lists the problems of a policy (400 invalid_policy).
type ValidationError struct{ Errors []FieldError }

func (e *ValidationError) Error() string {
	if len(e.Errors) == 0 {
		return "invalid policy"
	}
	return "invalid policy: " + e.Errors[0].Path + ": " + e.Errors[0].Message
}

// Purpose of a validation: links require a usable model, templates only warn.
const (
	ForLink     = "link"
	ForTemplate = "template"
)

// opt is a JSON field that tells "missing" from "null".
type opt[T any] struct {
	Set, Null bool
	V         T
}

func (o *opt[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		o.Null = true
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	return dec.Decode(&o.V)
}

// The raw (input) shape: every field optional so missing ones are reported.
type rawPolicy struct {
	V            opt[int]         `json:"v"`
	Limits       opt[rawLimits]   `json:"limits"`
	Models       opt[rawModels]   `json:"models"`
	Features     opt[rawFeatures] `json:"features"`
	SystemPrompt opt[string]      `json:"system_prompt"`
	Welcome      opt[string]      `json:"welcome"`
}

type rawLimits struct {
	Link        opt[limitGroup] `json:"link"`
	Session     opt[limitGroup] `json:"session"`
	Turn        opt[limitGroup] `json:"turn"`
	Rate        opt[limitGroup] `json:"rate"`
	Concurrency opt[limitGroup] `json:"concurrency"`
}

// limitGroup is a limits group with raw numbers (integers, or decimal
// credits).
type limitGroup = map[string]opt[json.RawMessage]

type rawModels struct {
	Allowed        opt[[]ModelRef] `json:"allowed"`
	Default        opt[ModelRef]   `json:"default"`
	GuestCanChoose opt[bool]       `json:"guest_can_choose"`
}

type rawFeatures struct {
	Attachments              opt[bool]     `json:"attachments"`
	AttachmentTypes          opt[[]string] `json:"attachment_types"`
	MaxAttachmentsPerMessage opt[int64]    `json:"max_attachments_per_message"`
	WebSearch                opt[bool]     `json:"web_search"`
	WebFetch                 opt[bool]     `json:"web_fetch"`
	CodeExecution            opt[bool]     `json:"code_execution"`
	ShowThinking             opt[bool]     `json:"show_thinking"`
	MaxEffort                opt[string]   `json:"max_effort"`
	Fast                     opt[bool]     `json:"fast"`
	Regenerate               opt[bool]     `json:"regenerate"`
	Edit                     opt[bool]     `json:"edit"`
	DeleteConversations      opt[bool]     `json:"delete_conversations"`
}

// Text limits.
const (
	MaxSystemPromptRunes = 100_000
	MaxWelcomeRunes      = 2000
	MaxAllowedModels     = 20
)

type checker struct {
	errs     []FieldError
	warnings []string
}

func (c *checker) fail(path, format string, args ...any) {
	c.errs = append(c.errs, FieldError{Path: path, Message: fmt.Sprintf(format, args...)})
}

func (c *checker) warn(format string, args ...any) {
	c.warnings = append(c.warnings, fmt.Sprintf(format, args...))
}

// intField reads a required (or nullable) integer of a limits group.
func (c *checker) intField(group limitGroup, path, key string, lo, hi int64, nullable bool) *int64 {
	p := path + "." + key
	v, ok := group[key]
	switch {
	case !ok || !v.Set:
		c.fail(p, "required")
		return nil
	case v.Null:
		if !nullable {
			c.fail(p, "must be an integer (null is not allowed)")
		}
		return nil
	}
	x, err := strconv.ParseInt(string(bytes.TrimSpace(v.V)), 10, 64)
	switch {
	case err != nil:
		c.fail(p, "must be an integer")
		return nil
	case x < lo || x > hi:
		c.fail(p, "must be between %d and %d", lo, hi)
		return nil
	}
	return &x
}

// creditField reads an optional credits value (missing or null = nil) in
// [lo, hi].
func (c *checker) creditField(group limitGroup, path, key string, lo, hi Credits) *Credits {
	p := path + "." + key
	v, ok := group[key]
	if !ok || !v.Set || v.Null {
		return nil
	}
	t := bytes.TrimSpace(v.V)
	if len(t) > 0 && t[0] == '"' {
		c.fail(p, "%s", errCreditsFormat)
		return nil
	}
	x, err := ParseCredits(string(t))
	switch {
	case err != nil:
		c.fail(p, "%s", err)
		return nil
	case x < lo || x > hi:
		c.fail(p, "must be between %s and %s", lo, hi)
		return nil
	}
	return &x
}

// Credit limit ranges (design 2.6).
var (
	minCreditLimit Credits = 1                // one micro-credit
	maxCreditLimit         = 1e6 * CreditUnit // a million credits
	maxTurnCredits         = 1e4 * CreditUnit
)

func (c *checker) unknownKeys(group limitGroup, path string, keys ...string) {
	for k := range group {
		if !slices.Contains(keys, k) {
			c.fail(path+"."+k, "unknown field")
		}
	}
}

func val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// Normalize decodes, validates and normalizes a policy (design 2.2). It
// returns *ValidationError for an invalid policy; warnings are advisory.
func Normalize(raw json.RawMessage, env Env, purpose string) (Policy, []string, error) {
	var rp rawPolicy
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&rp); err != nil {
		return Policy{}, nil, &ValidationError{Errors: []FieldError{{Path: "", Message: "invalid JSON: " + err.Error()}}}
	}
	if dec.More() {
		return Policy{}, nil, &ValidationError{Errors: []FieldError{{Path: "", Message: "unexpected data after the policy"}}}
	}
	c := &checker{}
	var p Policy
	switch {
	case !rp.V.Set || rp.V.Null:
		c.fail("v", "required")
	case rp.V.V != 1:
		c.fail("v", "unsupported version %d (want 1)", rp.V.V)
	}
	p.V = 1

	// limits
	if !rp.Limits.Set || rp.Limits.Null {
		c.fail("limits", "required")
	} else {
		l := rp.Limits.V
		group := func(o opt[limitGroup], path string) limitGroup {
			if !o.Set || o.Null {
				c.fail(path, "required")
				return nil
			}
			return o.V
		}
		if g := group(l.Link, "limits.link"); g != nil {
			c.unknownKeys(g, "limits.link", "turns", "input_tokens", "output_tokens", "web_searches", "web_fetches", "code_exec_turns", "sessions", "attach_bytes", "credits")
			p.Limits.Link = LinkLimits{
				Turns:         val(c.intField(g, "limits.link", "turns", 1, 1e6, false)),
				InputTokens:   val(c.intField(g, "limits.link", "input_tokens", 1, 1e10, false)),
				OutputTokens:  val(c.intField(g, "limits.link", "output_tokens", 1, 1e9, false)),
				WebSearches:   val(c.intField(g, "limits.link", "web_searches", 0, 1e6, false)),
				WebFetches:    val(c.intField(g, "limits.link", "web_fetches", 0, 1e6, false)),
				CodeExecTurns: val(c.intField(g, "limits.link", "code_exec_turns", 0, 1e6, false)),
				Sessions:      val(c.intField(g, "limits.link", "sessions", 1, 1e5, false)),
				AttachBytes:   val(c.intField(g, "limits.link", "attach_bytes", 0, max(env.ShareAttachQuota, 0), false)),
				Credits:       c.creditField(g, "limits.link", "credits", minCreditLimit, maxCreditLimit),
			}
		}
		if g := group(l.Session, "limits.session"); g != nil {
			c.unknownKeys(g, "limits.session", "turns", "input_tokens", "output_tokens", "web_searches", "web_fetches", "code_exec_turns", "conversations", "credits")
			p.Limits.Session = SessionLimits{
				Turns:         c.intField(g, "limits.session", "turns", 1, 1e6, true),
				InputTokens:   c.intField(g, "limits.session", "input_tokens", 1, 1e10, true),
				OutputTokens:  c.intField(g, "limits.session", "output_tokens", 1, 1e9, true),
				WebSearches:   c.intField(g, "limits.session", "web_searches", 0, 1e6, true),
				WebFetches:    c.intField(g, "limits.session", "web_fetches", 0, 1e6, true),
				CodeExecTurns: c.intField(g, "limits.session", "code_exec_turns", 0, 1e6, true),
				Conversations: c.intField(g, "limits.session", "conversations", 1, 1e6, true),
				Credits:       c.creditField(g, "limits.session", "credits", minCreditLimit, maxCreditLimit),
			}
		}
		if g := group(l.Turn, "limits.turn"); g != nil {
			c.unknownKeys(g, "limits.turn", "max_output_tokens", "max_input_tokens", "max_message_chars", "max_web_searches", "max_web_fetches", "max_continuations", "max_credits")
			p.Limits.Turn = TurnLimits{
				MaxOutputTokens:  val(c.intField(g, "limits.turn", "max_output_tokens", 256, 64000, false)),
				MaxInputTokens:   val(c.intField(g, "limits.turn", "max_input_tokens", 1000, 1_000_000, false)),
				MaxMessageChars:  val(c.intField(g, "limits.turn", "max_message_chars", 1, 200_000, false)),
				MaxWebSearches:   val(c.intField(g, "limits.turn", "max_web_searches", 0, env.WebSearchMaxUses, false)),
				MaxWebFetches:    val(c.intField(g, "limits.turn", "max_web_fetches", 0, env.WebFetchMaxUses, false)),
				MaxContinuations: val(c.intField(g, "limits.turn", "max_continuations", 0, env.PauseTurnMax, false)),
				MaxCredits:       c.creditField(g, "limits.turn", "max_credits", minCreditLimit, maxTurnCredits),
			}
		}
		if g := group(l.Rate, "limits.rate"); g != nil {
			c.unknownKeys(g, "limits.rate", "session_turns_per_minute", "session_turns_per_hour", "link_turns_per_minute")
			p.Limits.Rate = RateLimits{
				SessionTurnsPerMinute: c.intField(g, "limits.rate", "session_turns_per_minute", 1, 1e6, true),
				SessionTurnsPerHour:   c.intField(g, "limits.rate", "session_turns_per_hour", 1, 1e6, true),
				LinkTurnsPerMinute:    c.intField(g, "limits.rate", "link_turns_per_minute", 1, 1e6, true),
			}
		}
		if g := group(l.Concurrency, "limits.concurrency"); g != nil {
			c.unknownKeys(g, "limits.concurrency", "session_streams", "link_streams")
			p.Limits.Concurrency = Concurrency{
				SessionStreams: val(c.intField(g, "limits.concurrency", "session_streams", 1, max(env.MaxStreams, 1), false)),
				LinkStreams:    val(c.intField(g, "limits.concurrency", "link_streams", 1, max(env.MaxStreams, 1), false)),
			}
		}
	}

	// models
	if !rp.Models.Set || rp.Models.Null {
		c.fail("models", "required")
	} else {
		m := rp.Models.V
		switch {
		case !m.Allowed.Set || m.Allowed.Null:
			c.fail("models.allowed", "required")
		default:
			seen := map[ModelRef]bool{}
			for i, r := range m.Allowed.V {
				r = ModelRef{Provider: strings.TrimSpace(r.Provider), Model: strings.TrimSpace(r.Model)}
				if r.Provider == "" || r.Model == "" {
					c.fail(fmt.Sprintf("models.allowed[%d]", i), "provider and model are required")
					continue
				}
				if !seen[r] {
					seen[r] = true
					p.Models.Allowed = append(p.Models.Allowed, r)
				}
			}
			if n := len(p.Models.Allowed); n == 0 || n > MaxAllowedModels {
				c.fail("models.allowed", "must list 1 to %d models", MaxAllowedModels)
			}
		}
		if !m.Default.Set || m.Default.Null {
			c.fail("models.default", "required")
		} else {
			p.Models.Default = ModelRef{Provider: strings.TrimSpace(m.Default.V.Provider), Model: strings.TrimSpace(m.Default.V.Model)}
			if len(p.Models.Allowed) > 0 && !p.Models.Allows(p.Models.Default.Provider, p.Models.Default.Model) {
				c.fail("models.default", "must be one of the allowed models")
			}
		}
		if !m.GuestCanChoose.Set || m.GuestCanChoose.Null {
			c.fail("models.guest_can_choose", "required")
		}
		p.Models.GuestCanChoose = m.GuestCanChoose.V
	}

	// features
	if !rp.Features.Set || rp.Features.Null {
		c.fail("features", "required")
	} else {
		f := rp.Features.V
		boolean := func(o opt[bool], key string) bool {
			if !o.Set || o.Null {
				c.fail("features."+key, "required")
			}
			return o.V
		}
		p.Features.Attachments = boolean(f.Attachments, "attachments")
		p.Features.WebSearch = boolean(f.WebSearch, "web_search")
		p.Features.WebFetch = boolean(f.WebFetch, "web_fetch")
		p.Features.CodeExecution = boolean(f.CodeExecution, "code_execution")
		p.Features.ShowThinking = boolean(f.ShowThinking, "show_thinking")
		// Optional (added later; stored policies lack it): absent = off.
		if f.Fast.Set && f.Fast.Null {
			c.fail("features.fast", "must be a boolean")
		}
		p.Features.Fast = f.Fast.V
		p.Features.Regenerate = boolean(f.Regenerate, "regenerate")
		p.Features.Edit = boolean(f.Edit, "edit")
		p.Features.DeleteConversations = boolean(f.DeleteConversations, "delete_conversations")
		if !f.AttachmentTypes.Set || f.AttachmentTypes.Null {
			c.fail("features.attachment_types", "required")
		} else {
			p.Features.AttachmentTypes = []string{}
			for i, t := range f.AttachmentTypes.V {
				t = strings.TrimSpace(t)
				switch {
				case !slices.Contains(AttachmentTypes, t):
					c.fail(fmt.Sprintf("features.attachment_types[%d]", i), "must be one of image, pdf, text, office")
				case !slices.Contains(p.Features.AttachmentTypes, t):
					p.Features.AttachmentTypes = append(p.Features.AttachmentTypes, t)
				}
			}
		}
		switch o := f.MaxAttachmentsPerMessage; {
		case !o.Set || o.Null:
			c.fail("features.max_attachments_per_message", "required")
		case o.V < 1 || o.V > max(env.MaxPerMessage, 1):
			c.fail("features.max_attachments_per_message", "must be between 1 and %d", max(env.MaxPerMessage, 1))
		default:
			p.Features.MaxAttachmentsPerMessage = o.V
		}
		switch o := f.MaxEffort; {
		case !o.Set || o.Null:
			c.fail("features.max_effort", "required")
		default:
			e := strings.TrimSpace(o.V)
			if e != "" && !slices.Contains(provider.EffortLevels, e) {
				c.fail("features.max_effort", "must be one of \"\", low, medium, high, max")
			}
			p.Features.MaxEffort = e
		}
		if slices.Contains(p.Features.AttachmentTypes, AttachOffice) && !p.Features.CodeExecution {
			c.fail("features.attachment_types", "office files need code_execution")
		}
		if p.Features.WebFetch && !p.Features.WebSearch {
			c.fail("features.web_fetch", "web_fetch needs web_search")
		}
	}

	// texts
	if !rp.SystemPrompt.Set || rp.SystemPrompt.Null {
		c.fail("system_prompt", "required (may be empty)")
	} else {
		p.SystemPrompt = strings.TrimSpace(rp.SystemPrompt.V)
		if utf8.RuneCountInString(p.SystemPrompt) > MaxSystemPromptRunes {
			c.fail("system_prompt", "at most %d characters", MaxSystemPromptRunes)
		}
	}
	if !rp.Welcome.Set || rp.Welcome.Null {
		c.fail("welcome", "required (may be empty)")
	} else {
		p.Welcome = strings.TrimSpace(rp.Welcome.V)
		if utf8.RuneCountInString(p.Welcome) > MaxWelcomeRunes {
			c.fail("welcome", "at most %d characters", MaxWelcomeRunes)
		}
	}

	if len(c.errs) == 0 {
		normalizeModels(&p, env, purpose, c)
		sessionWarnings(p, c)
		if env.Weights != nil {
			for _, w := range CreditWarnings(p, *env.Weights, func(r ModelRef) bool {
				return env.ProviderEnabled != nil && env.ProviderEnabled(r.Provider)
			}) {
				c.warn("%s", w)
			}
			if env.HasCounter != nil && (p.Limits.Link.Credits != nil || p.Limits.Session.Credits != nil || p.Limits.Turn.MaxCredits != nil) {
				for _, r := range p.Models.Allowed {
					if env.ProviderEnabled != nil && env.ProviderEnabled(r.Provider) && !env.HasCounter(r.Provider) &&
						env.Weights.For(r.Provider, r.Model, 0).InputPerMTok > 0 {
						c.warn("model %s/%s cannot count input exactly; with a credit limit and a positive input weight guests cannot use it", r.Provider, r.Model)
					}
				}
			}
		}
		if !env.AttachmentsEnabled && p.Features.Attachments {
			c.warn("attachments are disabled on this server (no storage configured)")
		}
	}
	if len(c.errs) > 0 {
		return Policy{}, nil, &ValidationError{Errors: c.errs}
	}
	if c.warnings == nil {
		c.warnings = []string{}
	}
	return p, c.warnings, nil
}

// normalizeModels checks model availability and clamps max_output_tokens
// to the largest output limit of the allowed models.
func normalizeModels(p *Policy, env Env, purpose string, c *checker) {
	usable := 0
	var maxOut int64
	anyTool := false
	for _, r := range p.Models.Allowed {
		enabled := env.ProviderEnabled != nil && env.ProviderEnabled(r.Provider)
		switch {
		case !enabled:
			c.warn("model %s/%s: provider %s is not enabled on this server", r.Provider, r.Model, r.Provider)
			continue
		case GuestNeedsExactInput(r.Provider) && (env.HasCounter == nil || !env.HasCounter(r.Provider)):
			c.fail("models.allowed", "provider %s requires exact input counting for guests", r.Provider)
			continue
		case env.HasModel != nil && !env.HasModel(r.Provider, r.Model):
			c.warn("model %s/%s is not in the provider's current model list", r.Provider, r.Model)
		}
		usable++
		if env.OutputLimit != nil {
			if n := env.OutputLimit(r.Provider, r.Model); n > maxOut {
				maxOut = n
			}
		}
		var caps provider.Capabilities
		if env.Caps != nil {
			caps = env.Caps(r.Provider, r.Model)
		}
		t := EffectiveTools(*p, r.Provider, caps)
		anyTool = anyTool || t.WebSearch || t.WebFetch || t.CodeExecution
	}
	if usable == 0 {
		if purpose == ForLink {
			c.fail("models.allowed", "none of the allowed models is available on this server now")
		} else {
			c.warn("none of the allowed models is available on this server now")
		}
	}
	if maxOut > 0 && p.Limits.Turn.MaxOutputTokens > maxOut {
		p.Limits.Turn.MaxOutputTokens = max(maxOut, 256)
	}
	if usable > 0 && !anyTool && (p.Features.WebSearch || p.Features.WebFetch || p.Features.CodeExecution) {
		c.warn("no tool can be enforced for guests with the allowed models (only Anthropic web search, web fetch and code execution can); guests get no tools")
	}
}

func sessionWarnings(p Policy, c *checker) {
	s, l := p.Limits.Session, p.Limits.Link
	for _, x := range []struct {
		name string
		s    *int64
		l    int64
	}{{"turns", s.Turns, l.Turns}, {"input_tokens", s.InputTokens, l.InputTokens}, {"output_tokens", s.OutputTokens, l.OutputTokens},
		{"web_searches", s.WebSearches, l.WebSearches}, {"web_fetches", s.WebFetches, l.WebFetches}, {"code_exec_turns", s.CodeExecTurns, l.CodeExecTurns}} {
		if x.s != nil && *x.s > x.l {
			c.warn("limits.session.%s (%d) is above the link limit (%d); the link limit applies", x.name, *x.s, x.l)
		}
	}
	if s.Credits != nil && l.Credits != nil && *s.Credits > *l.Credits {
		c.warn("limits.session.credits (%s) is above the link limit (%s); the link limit applies", *s.Credits, *l.Credits)
	}
}

// ParseStored decodes a stored (already normalized) policy. Unknown fields
// are tolerated so a newer binary's additions do not break an older read.
func ParseStored(raw []byte) (Policy, error) {
	var p Policy
	if err := json.Unmarshal(raw, &p); err != nil {
		return Policy{}, err
	}
	if p.V != 1 {
		return Policy{}, errors.New("unsupported stored policy version")
	}
	return p, nil
}

// MustJSON marshals a policy.
func (p Policy) MustJSON() json.RawMessage {
	if p.Features.AttachmentTypes == nil {
		p.Features.AttachmentTypes = []string{}
	}
	if p.Models.Allowed == nil {
		p.Models.Allowed = []ModelRef{}
	}
	b, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return b
}
