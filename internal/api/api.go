// Package api implements the JSON REST + SSE API used by the SPA.
package api

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/semaphore"

	"ai-chat/internal/auth"
	"ai-chat/internal/blob"
	"ai-chat/internal/db"
	"ai-chat/internal/mcp"
	"ai-chat/internal/provider"
)

// Store is the persistence the API needs; *db.Store implements it. Every
// method that addresses a conversation takes a db.Scope (owner, guest
// session, or the owner's read-only view of a link).
type Store interface {
	ListConversations(ctx context.Context, scope db.Scope, limit int, after *db.ConversationCursor) ([]db.ConversationSummary, error)
	CreateConversation(ctx context.Context, scope db.Scope, c db.Conversation) (db.Conversation, error)
	GetConversation(ctx context.Context, scope db.Scope, id string) (db.Conversation, error)
	UpdateConversation(ctx context.Context, scope db.Scope, id string, p db.ConversationPatch) (db.Conversation, error)
	DeleteConversation(ctx context.Context, scope db.Scope, id string) error
	ListMessagesPage(ctx context.Context, scope db.Scope, conversationID string, limit int, before string) ([]db.Message, bool, error)
	StartTurn(ctx context.Context, p db.StartTurnParams) (db.Turn, error)
	SaveMessageProgress(ctx context.Context, id, content string, parts []byte) (bool, error)
	HeartbeatMessage(ctx context.Context, id string) (bool, error)
	FinishMessage(ctx context.Context, id string, f db.MessageFinal) (db.Message, bool, error)
	MarkStaleStreaming(ctx context.Context, olderThan time.Duration, conversationID string) (int64, error)
	CountVisible(ctx context.Context, ids []string) (int, error)
	SetAutoTitle(ctx context.Context, id, provisional, firstUserID, title string) (bool, error)
	// GetMessageParts returns the stored parts of a visible message (with
	// server-only fields) or ErrNotFound.
	GetMessageParts(ctx context.Context, scope db.Scope, id string) ([]byte, error)
	AttachmentStore
	ShareStore
}

// AttachmentStore is the attachment persistence; *db.Store implements it.
type AttachmentStore interface {
	CreateAttachment(ctx context.Context, scope db.Scope, n db.NewAttachment) (db.AttachmentMeta, error)
	GetAttachment(ctx context.Context, scope db.Scope, id string) (db.StoredAttachment, error)
	ReserveStorage(ctx context.Context, n, quota int64) error
	ReleaseStorage(ctx context.Context, n int64) error
	RecalcStorage(ctx context.Context) (int64, error)
	UploadGuard(ctx context.Context) (func(), error)
	EnqueueS3Deletion(ctx context.Context, key string, size int64) error
	// PublishGeneratedFile records a stored generated file for a streaming
	// assistant message (db.ErrNotStreaming once it is not).
	PublishGeneratedFile(ctx context.Context, msgID string, n db.NewAttachment) (db.AttachmentMeta, error)
	// AttachmentByObjectKey finds the attachment of an object (ErrNotFound).
	AttachmentByObjectKey(ctx context.Context, key string) (db.AttachmentMeta, error)
	// EnqueueFileDeletion queues the deletion of a provider file.
	EnqueueFileDeletion(ctx context.Context, target, ref, account string) error
	PublishRef(ctx context.Context, id, target, account, ref, name string, expires time.Time) error
	CollectGarbage(ctx context.Context, p db.GCParams) (int, error)
	ClaimBlobDeletions(ctx context.Context, limit int, claimFor time.Duration) ([]db.BlobDeletion, error)
	CompleteBlobDeletion(ctx context.Context, d db.BlobDeletion) error
	RetryBlobDeletion(ctx context.Context, d db.BlobDeletion, cause string) error
	KnownObjectKeys(ctx context.Context, keys []string) (map[string]bool, error)
}

// Options tunes the API server. Zero values get sensible defaults.
type Options struct {
	AuthDisabled bool
	// Partial content is persisted when either threshold is crossed; a ticker
	// also flushes dirty content every SaveInterval even without new deltas.
	SaveInterval time.Duration // default 1s
	SaveChars    int           // default 2000
	// StaleAfter: streaming messages without a heartbeat for this long are
	// treated as dead (default 45s). LeaseRenew is how often a live stream
	// touches updated_at when nothing else was written (default
	// min(10s, StaleAfter/3)).
	StaleAfter time.Duration
	LeaseRenew time.Duration
	// Heartbeat is the SSE keep-alive comment interval (default 15s).
	Heartbeat time.Duration
	// WriteTimeout bounds each SSE write so a stalled client cannot block
	// persistence (default 10s).
	WriteTimeout time.Duration
	// FinalWriteTimeout is the budget for the terminal DB write after a
	// stream ends, retries included (default 10s).
	FinalWriteTimeout time.Duration
	// BodyReadTimeout bounds reading a JSON request body (default 30s).
	BodyReadTimeout time.Duration
	// DBTimeout bounds each DB operation of a running stream (progress,
	// heartbeat, one final-write attempt). Default min(5s, LeaseRenew/2).
	DBTimeout time.Duration
	// LocalWait: how long a new turn waits for this process's previous stream
	// on the same conversation to wind down (stop → regenerate). Default 3s.
	LocalWait time.Duration
	// TitleModel selects the auto-title model: "provider:model", TitleOff
	// to disable, or "" for the cheapest available (see titleModel).
	TitleModel string

	// Generation bounds (see config). Zero values get the defaults.
	ConversationMaxBytes int64         // default 8 MiB
	MaxConcurrentStreams int           // default 4
	MaxOutputBytes       int           // default 2 MiB
	UpstreamIdleTimeout  time.Duration // default 180s
	GenerationTimeout    time.Duration // default 30m

	// TurnMaxBytes bounds everything one turn accumulates (default 4 MiB).
	TurnMaxBytes int64
	// BigBufferBytes is the process-wide budget for large in-memory buffers
	// (inline attachments), default 96 MiB; BigBufferWait bounds the wait
	// for it (default 30s, then "server busy").
	BigBufferBytes int64
	BigBufferWait  time.Duration

	// Generated files (code execution output, design 4.4): FinalizeTimeout
	// bounds the wait for them after the provider stream ended (default
	// 60s, within GenerationTimeout); GeneratedFileMaxBytes caps one file
	// (default 32 MiB), GeneratedTurnMaxBytes all files of one answer
	// (default 64 MiB); at most GeneratedMaxFiles files per answer (20).
	FinalizeTimeout       time.Duration
	GeneratedFileMaxBytes int64
	GeneratedTurnMaxBytes int64
	GeneratedMaxFiles     int

	// PrivacyHTML is served at /privacy instead of the bundled page (nil =
	// the bundled page).
	PrivacyHTML []byte
	// BuildID identifies the SPA build (reported to clients, which show a
	// reload banner when theirs differs).
	BuildID string

	// Blob enables attachments (nil = disabled; SetBlob can enable them later).
	Blob blob.Store
	// Attachment limits (zero values get the defaults).
	Attach AttachOptions

	// Share links (docs/share-links-design.md); zero values get defaults.
	Share ShareOptions

	// MCP are the connectors (nil = disabled).
	MCP *mcp.Manager
}

// AttachOptions are the attachment limits and job periods.
type AttachOptions struct {
	ImageMaxBytes int64 // default 10 MiB
	PDFMaxBytes   int64 // default 32 MiB
	TextMaxBytes  int64 // one text file, default 2 MiB
	FileMaxBytes  int64 // one office/data or audio/video file, default 32 MiB
	// TextRequestMax caps the text documents of one request (default
	// 3 MiB); TextContextMax: with code execution in a separate container,
	// larger text files go only into the container (default 256 KiB).
	TextRequestMax  int64
	TextContextMax  int64
	MaxPerMessage   int           // default 10
	MessageMaxBytes int64         // default 64 MiB
	QuotaBytes      int64         // default 5 GiB
	UnboundTTL      time.Duration // default 24h (unsent uploads)
	UnreferencedTTL time.Duration // default 24h (uploads no message references)
	GCInterval      time.Duration // default 10m
	DeleteInterval  time.Duration // default 1m
	ReconcileEvery  time.Duration // default 7 days
	MaxUploads      int           // concurrent uploads, default 2
}

// Server serves /api/*.
type Server struct {
	store     Store
	providers *provider.Registry
	opts      Options

	streams sync.WaitGroup // in-flight generation handlers
	slots   chan struct{}  // admission: one token per running generation
	uploads chan struct{}  // admission: one token per running upload
	// bigBuffers is the process-wide byte budget for large in-memory
	// buffers, acquired before such a buffer is built.
	bigBuffers *semaphore.Weighted

	// Background jobs (auto titles): bounded by bgCtx, which WaitStreams
	// cancels if they outlive its deadline.
	bg       sync.WaitGroup
	bgCtx    context.Context
	bgCancel context.CancelFunc

	blobStore atomic.Pointer[blobHolder]
	jobsMu    sync.Mutex
	jobsCtx   context.Context
	jobsOnce  sync.Once

	mu           sync.Mutex
	active       map[string]*activeStream // conversation id -> stream running in this process
	shuttingDown bool                     // BeginShutdown was called

	titleWarnMu sync.Mutex
	titleWarned map[string]time.Time // provider:model -> last Warn about a failed title job

	// Guests (design 3.8): a guest turn takes a slot of slots and of
	// guestSlots, a guest upload one of uploads and guestUploads; guest
	// big buffers come out of guestBig first (owner's share stays free).
	// All per process.
	guestSlots   chan struct{}
	guestUploads chan struct{}
	guestBig     *semaphore.Weighted
	guestDB      chan struct{}
	limits       *guestLimits
}

// New creates an API server.
func New(store Store, providers *provider.Registry, opts Options) *Server {
	if opts.SaveInterval <= 0 {
		opts.SaveInterval = time.Second
	}
	if opts.SaveChars <= 0 {
		opts.SaveChars = 2000
	}
	if opts.StaleAfter <= 0 {
		opts.StaleAfter = 45 * time.Second
	}
	if opts.LeaseRenew <= 0 {
		opts.LeaseRenew = min(10*time.Second, opts.StaleAfter/3)
	}
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = 15 * time.Second
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = 10 * time.Second
	}
	if opts.FinalWriteTimeout <= 0 {
		opts.FinalWriteTimeout = 10 * time.Second
	}
	if opts.LocalWait <= 0 {
		opts.LocalWait = 3 * time.Second
	}
	if opts.BodyReadTimeout <= 0 {
		opts.BodyReadTimeout = 30 * time.Second
	}
	if opts.DBTimeout <= 0 {
		opts.DBTimeout = min(5*time.Second, opts.LeaseRenew/2)
	}
	if opts.ConversationMaxBytes <= 0 {
		opts.ConversationMaxBytes = 8 << 20
	}
	if opts.MaxConcurrentStreams <= 0 {
		opts.MaxConcurrentStreams = 4
	}
	if opts.MaxOutputBytes <= 0 {
		opts.MaxOutputBytes = 2 << 20
	}
	if opts.UpstreamIdleTimeout <= 0 {
		opts.UpstreamIdleTimeout = 180 * time.Second
	}
	if opts.GenerationTimeout <= 0 {
		opts.GenerationTimeout = 30 * time.Minute
	}
	if opts.TurnMaxBytes <= 0 {
		opts.TurnMaxBytes = 4 << 20
	}
	if opts.BigBufferBytes <= 0 {
		opts.BigBufferBytes = 96 << 20
	}
	if opts.BigBufferWait <= 0 {
		opts.BigBufferWait = 30 * time.Second
	}
	setDefault(&opts.FinalizeTimeout, 60*time.Second)
	setDefault(&opts.GeneratedFileMaxBytes, 32<<20)
	setDefault(&opts.GeneratedTurnMaxBytes, 64<<20)
	setDefault(&opts.GeneratedMaxFiles, 20)
	a := &opts.Attach
	setDefault(&a.ImageMaxBytes, 10<<20)
	setDefault(&a.PDFMaxBytes, 32<<20)
	setDefault(&a.TextMaxBytes, 2<<20)
	setDefault(&a.FileMaxBytes, 32<<20)
	setDefault(&a.TextRequestMax, 3<<20)
	setDefault(&a.TextContextMax, 256<<10)
	setDefault(&a.MaxPerMessage, 10)
	setDefault(&a.MessageMaxBytes, 64<<20)
	setDefault(&a.QuotaBytes, 5<<30)
	setDefault(&a.UnboundTTL, 24*time.Hour)
	setDefault(&a.UnreferencedTTL, 24*time.Hour)
	setDefault(&a.GCInterval, 10*time.Minute)
	setDefault(&a.DeleteInterval, time.Minute)
	setDefault(&a.ReconcileEvery, 7*24*time.Hour)
	setDefault(&a.MaxUploads, 2)
	opts.Share.defaults(opts)
	s := &Server{
		store: store, providers: providers, opts: opts,
		slots:        make(chan struct{}, opts.MaxConcurrentStreams),
		uploads:      make(chan struct{}, opts.Attach.MaxUploads),
		bigBuffers:   semaphore.NewWeighted(opts.BigBufferBytes),
		active:       map[string]*activeStream{},
		titleWarned:  map[string]time.Time{},
		guestSlots:   make(chan struct{}, opts.Share.MaxStreams),
		guestUploads: make(chan struct{}, 1),
		guestBig:     semaphore.NewWeighted(opts.Share.GuestBigBufferBytes),
		guestDB:      make(chan struct{}, opts.Share.GuestDBConcurrency),
		limits:       newGuestLimits(opts.Share),
	}
	s.bgCtx, s.bgCancel = context.WithCancel(context.Background())
	if opts.Blob != nil {
		s.blobStore.Store(&blobHolder{opts.Blob})
	}
	s.store = &slotStore{Store: store, sem: s.guestDB}
	return s
}

func setDefault[T int | int64 | time.Duration](p *T, v T) {
	if *p <= 0 {
		*p = v
	}
}

// AttachmentsEnabled reports whether uploads are possible.
func (s *Server) AttachmentsEnabled() bool { return s.objects() != nil }

// objects returns the attachment object store, or nil while attachments
// are disabled.
func (s *Server) objects() blob.Store {
	if h := s.blobStore.Load(); h != nil {
		return h.st
	}
	return nil
}

type blobHolder struct{ st blob.Store }

// SetBlob enables attachments with st (e.g. once the bucket check
// succeeds after startup) and starts the attachment jobs if
// StartAttachmentJobs was called.
func (s *Server) SetBlob(st blob.Store) {
	if st == nil {
		return
	}
	s.blobStore.Store(&blobHolder{st})
	s.jobsMu.Lock()
	ctx := s.jobsCtx
	s.jobsMu.Unlock()
	if ctx != nil {
		s.jobsOnce.Do(func() { s.startJobs(ctx) })
	}
}

// Register mounts the API routes on mux.
func (s *Server) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/me", s.handleMe)
	mux.HandleFunc("GET /api/models", s.handleModels)
	mux.HandleFunc("GET /api/conversations", s.handleListConversations)
	mux.HandleFunc("POST /api/conversations", s.handleCreateConversation)
	mux.HandleFunc("GET /api/conversations/{id}", s.handleGetConversation)
	mux.HandleFunc("PATCH /api/conversations/{id}", s.handlePatchConversation)
	mux.HandleFunc("DELETE /api/conversations/{id}", s.handleDeleteConversation)
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.handleSend)
	mux.HandleFunc("POST /api/conversations/{id}/regenerate", s.handleRegenerate)
	mux.HandleFunc("POST /api/conversations/{id}/edit", s.handleEdit)
	mux.HandleFunc("POST /api/conversations/{id}/stop", s.handleStop)
	mux.HandleFunc("POST /api/attachments", s.handleUpload)
	mux.HandleFunc("GET /api/attachments/{id}", s.handleServeAttachment)
	mux.HandleFunc("GET /api/messages/{id}/search-suggestion", s.handleSearchSuggestion)
	s.registerConnectors(mux)
	s.registerShareOwner(mux)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, CodeNotFound, "not found")
	})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"email":         auth.EmailFromContext(r.Context()),
		"auth_disabled": s.opts.AuthDisabled,
	})
}

type providerJSON struct {
	ID       string           `json:"id"`
	Name     string           `json:"name"`
	FullName string           `json:"full_name,omitempty"`
	Models   []provider.Model `json:"models"`
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	ps := []providerJSON{}
	for _, p := range s.providers.List() {
		ms := p.Models()
		if ms == nil {
			ms = []provider.Model{}
		}
		if _, ok := p.(provider.CapsProvider); ok {
			for i := range ms {
				c := provider.CapsOf(p, ms[i].ID)
				if c.Efforts == nil {
					c.Efforts = []string{}
				}
				ms[i].Caps = &c
			}
		}
		pj := providerJSON{ID: p.ID(), Name: p.Name(), Models: ms}
		if fn, ok := p.(provider.FullNamer); ok {
			pj.FullName = fn.FullName()
		}
		ps = append(ps, pj)
	}
	dp, dm := s.providers.Default()
	a := s.opts.Attach
	writeJSON(w, http.StatusOK, map[string]any{
		"providers": ps,
		"default":   map[string]string{"provider": dp, "model": dm},
		"build":     s.opts.BuildID,
		"limits": map[string]any{
			"attachments":       s.AttachmentsEnabled(),
			"image_max_bytes":   a.ImageMaxBytes,
			"pdf_max_bytes":     a.PDFMaxBytes,
			"text_max_bytes":    a.TextMaxBytes,
			"file_max_bytes":    a.FileMaxBytes,
			"audio_max_bytes":   s.audioMaxBytes(),
			"video_max_bytes":   s.videoMaxBytes(),
			"max_per_message":   a.MaxPerMessage,
			"message_max_bytes": a.MessageMaxBytes,
			"mime_types":        blob.MIMETypes,
		},
	})
}
