// Command server runs the ai-chat HTTP server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ai-chat/internal/api"
	"ai-chat/internal/auth"
	"ai-chat/internal/blob"
	"ai-chat/internal/config"
	"ai-chat/internal/db"
	"ai-chat/internal/googleid"
	"ai-chat/internal/mcp"
	"ai-chat/internal/provider"
	"ai-chat/internal/provider/setup"
	"ai-chat/web"
)

func main() {
	envFile := flag.String("env-file", ".env", "optional dotenv file (existing environment variables take precedence)")
	flag.Parse()

	// LOG_LEVEL is read from the process environment only (before .env),
	// so it also covers config loading. debug shows e.g. auto-title failures.
	var level slog.Level
	if err := level.UnmarshalText([]byte(os.Getenv("LOG_LEVEL"))); err != nil || os.Getenv("LOG_LEVEL") == "" {
		level = slog.LevelInfo
	}
	slog.SetDefault(slog.New(api.LogHandler{Handler: dropNoise{slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})}}))
	if err := run(*envFile); err != nil {
		slog.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(envFile string) error {
	if err := config.LoadDotEnv(envFile); err != nil {
		return fmt.Errorf("load %s: %w", envFile, err)
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	for _, d := range cfg.Deprecations {
		slog.Warn("deprecated setting: " + d)
	}
	if cfg.AuthDisabled {
		slog.Warn("AUTH IS DISABLED — development mode only")
	}
	if cfg.ShareLinks {
		slog.Info("share links enabled", "dev", cfg.ShareDev, "route_header_required", cfg.RouteHeaderRequired, "trusted_proxies", len(cfg.TrustedProxies))
	}

	var privacyHTML []byte
	if cfg.PrivacyFile != "" {
		b, err := os.ReadFile(cfg.PrivacyFile)
		if err != nil {
			return fmt.Errorf("PRIVACY_FILE: %w", err)
		}
		if len(b) == 0 {
			return fmt.Errorf("PRIVACY_FILE: %s is empty", cfg.PrivacyFile)
		}
		privacyHTML = b
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := waitForDB(ctx, pool.Ping); err != nil {
		return err
	}
	// Applying migrations (and waiting for another instance holding the
	// migration lock) may take much longer than a connection attempt.
	mctx, mcancel := context.WithTimeout(ctx, 10*time.Minute)
	err = db.Migrate(mctx, pool)
	mcancel()
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	store := db.NewStore(pool)
	sweepCtx, stopSweep := context.WithCancel(context.Background())
	defer stopSweep()
	go sweepStale(sweepCtx, store, cfg.StreamStaleAfter)
	go watchDB(sweepCtx, pool.Ping)

	registry := setup.FromConfig(ctx, cfg)
	blobStore, pendingBlob := attachmentStore(ctx, cfg)
	// The app sign-in is on only with OAuth client ids (an interface: never
	// a typed nil).
	var appVerifier api.AppVerifier
	if len(cfg.AppGoogleClientIDs) > 0 {
		v, err := googleid.New(googleid.Options{Audiences: cfg.AppGoogleClientIDs})
		if err != nil {
			return err
		}
		appVerifier = v
		slog.Info("app sign-in enabled", "client_ids", len(cfg.AppGoogleClientIDs), "device_ttl", cfg.AppDeviceTTL.String())
	}
	connectors, err := connectorManager(cfg, store)
	if err != nil {
		return err
	}
	apiServer := api.New(store, registry, api.Options{
		PrivacyHTML:  privacyHTML,
		AuthDisabled: cfg.AuthDisabled, StaleAfter: cfg.StreamStaleAfter, TitleModel: cfg.TitleModel,
		ConversationMaxBytes:  cfg.ConversationMaxBytes,
		MaxConcurrentStreams:  cfg.MaxConcurrentStreams,
		MaxOutputBytes:        cfg.MaxOutputBytes,
		UpstreamIdleTimeout:   cfg.UpstreamIdleTimeout,
		GenerationTimeout:     cfg.GenerationTimeout,
		TurnMaxBytes:          cfg.TurnMaxBytes,
		BigBufferBytes:        cfg.BigBufferBytes,
		FinalizeTimeout:       cfg.FinalizeTimeout,
		GeneratedFileMaxBytes: cfg.GeneratedFileMaxBytes,
		GeneratedTurnMaxBytes: cfg.GeneratedTurnMaxBytes,
		BuildID:               api.BuildID(web.Dist()),
		Blob:                  blobStore,
		Attach: api.AttachOptions{
			ImageMaxBytes:   cfg.AttachImageMaxBytes,
			PDFMaxBytes:     cfg.AttachPDFMaxBytes,
			TextMaxBytes:    cfg.AttachTextMaxBytes,
			FileMaxBytes:    cfg.AttachFileMaxBytes,
			TextRequestMax:  cfg.AttachTextRequestMaxBytes,
			TextContextMax:  cfg.AttachTextContextMaxBytes,
			MaxPerMessage:   cfg.AttachMaxPerMessage,
			MessageMaxBytes: cfg.AttachMessageMaxBytes,
			QuotaBytes:      cfg.AttachQuotaBytes,
			UnboundTTL:      cfg.AttachUnboundTTL,
			GCInterval:      cfg.AttachGCInterval,
			DeleteInterval:  cfg.AttachDeleteInterval,
		},
		Share: api.ShareOptions{
			Enabled:              cfg.ShareLinks,
			Dev:                  cfg.ShareDev,
			MaxStreams:           cfg.ShareMaxConcurrentStreams,
			AttachQuotaBytes:     cfg.ShareAttachQuotaBytes,
			ConversationMaxBytes: cfg.ShareConversationMaxBytes,
			SessionTTL:           cfg.ShareSessionTTL,
			Retention:            cfg.ShareRetention,
			TrustedProxies:       cfg.TrustedProxies,
			AuthHeader:           cfg.AuthHeader,
			WebSearchMaxUses:     cfg.WebSearchMaxUses,
			WebFetchMaxUses:      cfg.WebFetchMaxUses,
			PauseTurnMax:         cfg.PauseTurnMax,
			IPv6PrefixBits:       cfg.ShareIPv6PrefixBits,
			AppVerifier:          appVerifier,
			DeviceTTL:            cfg.AppDeviceTTL,
		},
		MCP: connectors,
	})
	apiServer.StartAttachmentJobs(sweepCtx)
	apiServer.StartShareJobs(sweepCtx)
	if pendingBlob != nil {
		go retryBucket(sweepCtx, pendingBlob, cfg.S3Bucket, apiServer.SetBlob)
	}
	health := api.NewHealth()

	root := http.NewServeMux()
	health.Register(root) // probes bypass auth and request logging
	root.Handle("/", api.LogRequestsIP(cfg.TrustedProxies, appHandler(cfg, apiServer)))

	srv := &http.Server{
		Addr:    cfg.ListenAddr,
		Handler: root,
		// Request headers must arrive within 10s; JSON bodies get their own
		// read deadline in the API (bodyReadTimeout).
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		// No WriteTimeout: SSE responses are long-lived.
		BaseContext: func(net.Listener) context.Context { return context.Background() },
	}

	errCh := make(chan error, 1)
	go func() {
		slog.Info("listening", "addr", cfg.ListenAddr, "providers", registry.IDs())
		errCh <- srv.ListenAndServe()
	}()
	health.SetReady(true)

	select {
	case err := <-errCh:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	stop() // a second signal kills the process immediately

	// Graceful shutdown: fail readiness, stop accepting, let in-flight
	// requests (including SSE streams) finish within the timeout.
	slog.Info("shutting down", "timeout", cfg.ShutdownTimeout.String())
	health.SetReady(false)
	if cfg.ShutdownDelay > 0 {
		slog.Info("draining before closing listener", "delay", cfg.ShutdownDelay.String())
		time.Sleep(cfg.ShutdownDelay)
	}
	sctx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	// Generated files still being stored get the shutdown budget minus a
	// margin; then their savers are cancelled so they remove what is
	// unpublished and the streams write their final state in time.
	abortFiles := time.AfterFunc(max(0, cfg.ShutdownTimeout-shutdownFileMargin), apiServer.BeginShutdown)
	defer abortFiles.Stop()
	if err := srv.Shutdown(sctx); err != nil {
		slog.Warn("graceful shutdown timed out; closing remaining connections", "err", err)
		apiServer.BeginShutdown()
		// Generation does not depend on the request: stop it explicitly
		// (streams end as "interrupted"), then close the connections.
		apiServer.StopStreams()
		_ = srv.Close()
	}
	// Give stream handlers a moment to write their final status before the
	// pool closes.
	wctx, wcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer wcancel()
	if err := apiServer.WaitStreams(wctx); err != nil {
		slog.Warn("streams did not finish", "err", err)
	}
	slog.Info("shutdown complete")
	return nil
}

// connectorManager sets up the MCP connectors. Without MCP_ENCRYPTION_KEY
// only servers that need no credentials can be connected.
func connectorManager(cfg *config.Config, store *db.Store) (*mcp.Manager, error) {
	o := mcp.Options{PrivateCIDRs: cfg.MCPPrivateCIDRs}
	if cfg.MCPKey == nil {
		slog.Info("connectors: MCP_ENCRYPTION_KEY is not set; only MCP servers without credentials can be connected")
	} else {
		sealer, err := mcp.NewSealer(cfg.MCPKey)
		if err != nil {
			return nil, fmt.Errorf("MCP_ENCRYPTION_KEY: %w", err)
		}
		o.Sealer = sealer
	}
	return mcp.New(store, o), nil
}

// appHandler is the application behind the probes (docs/share-links-
// design.md 1.3): the path decides the chain. Owner paths: route marker ->
// owner auth -> CSRF guard -> owner mux (API and SPA). Public paths (/s/,
// /api/guest/, the static files): identity headers removed -> guest mux,
// which never consults owner auth.
func appHandler(cfg *config.Config, apiServer *api.Server) http.Handler {
	owner := http.NewServeMux()
	apiServer.Register(owner)
	owner.Handle("/", api.SPAHandler(web.Dist()))
	return api.NewRoot(api.RootConfig{
		Owner:               owner,
		Public:              apiServer.GuestHandler(web.Dist()),
		Auth:                auth.Options{Header: cfg.AuthHeader, AllowedEmails: cfg.AllowedEmails, Disabled: cfg.AuthDisabled},
		RouteHeader:         cfg.RouteHeader,
		RouteHeaderRequired: cfg.RouteHeaderRequired,
	})
}

// shutdownFileMargin is how long before the shutdown deadline generated-file
// savers are cancelled (their cleanup and the final writes need time).
const shutdownFileMargin = 20 * time.Second

// attachmentStore connects the attachment bucket. It returns the store
// when the bucket exists; when it cannot be confirmed yet (missing,
// unreachable, no permission) it returns pending instead, which
// retryBucket keeps checking. Both are nil when S3 is not configured. The
// app never creates the bucket (its user may not); startup goes on either
// way, with attachments disabled until the bucket is there.
func attachmentStore(ctx context.Context, cfg *config.Config) (st, pending blob.Store) {
	if !cfg.AttachmentsConfigured() {
		slog.Info("attachments disabled: S3_ENDPOINT, S3_BUCKET, S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY are not all set")
		return nil, nil
	}
	m, err := blob.NewMinIO(blob.Config{Endpoint: cfg.S3Endpoint, Bucket: cfg.S3Bucket, Region: cfg.S3Region,
		AccessKey: cfg.S3AccessKeyID, SecretKey: cfg.S3SecretAccessKey})
	if err != nil {
		slog.Warn("attachments disabled: invalid S3 settings", "err", err)
		return nil, nil
	}
	if err := checkBucket(ctx, m); err != nil {
		slog.Warn("attachments disabled until the bucket is available (retrying in the background)", "bucket", cfg.S3Bucket, "err", provider.StripURLQuery(err.Error()))
		return nil, m
	}
	slog.Info("attachments enabled", "bucket", cfg.S3Bucket)
	return m, nil
}

func checkBucket(ctx context.Context, st blob.Store) error {
	ectx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ok, err := st.Exists(ectx)
	switch {
	case err != nil:
		return err
	case !ok:
		return errors.New("the bucket does not exist (it is not created automatically)")
	}
	return nil
}

// retryBucket re-checks the bucket with backoff (30s doubling to 10m) and
// enables attachments once it is there.
func retryBucket(ctx context.Context, st blob.Store, bucket string, enable func(blob.Store)) {
	wait := 30 * time.Second
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if err := checkBucket(ctx, st); err != nil {
			slog.Debug("attachment bucket still unavailable", "bucket", bucket, "err", provider.StripURLQuery(err.Error()))
			wait = min(2*wait, 10*time.Minute)
			continue
		}
		slog.Info("attachments enabled: the bucket is available now", "bucket", bucket)
		enable(st)
		return
	}
}

// waitForDB retries while the database is not reachable yet (e.g. the pod
// started before Postgres), up to ~1 minute, 15s per attempt.
func waitForDB(ctx context.Context, ping func(context.Context) error) error {
	var err error
	for attempt := 1; attempt <= 12; attempt++ {
		actx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err = ping(actx)
		cancel()
		if err == nil {
			return nil
		}
		slog.Warn("database not reachable yet", "attempt", attempt, "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return fmt.Errorf("database unreachable: %w", err)
}

// sweepStale marks streaming messages with an expired lease (crashed or
// killed server) as interrupted: once at startup, then every 30s.
func sweepStale(ctx context.Context, store *db.Store, staleAfter time.Duration) {
	every := min(30*time.Second, staleAfter)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		sctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		n, err := store.MarkStaleStreaming(sctx, staleAfter, "")
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("sweep stale streaming messages", "err", err)
		} else if n > 0 {
			slog.Info("marked stale streaming messages as interrupted", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// watchDB pings the database every 30s and logs failures at Warn (and the
// recovery at Info). /readyz deliberately does not depend on the database.
func watchDB(ctx context.Context, ping func(context.Context) error) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	var failing bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := ping(pctx)
		cancel()
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			slog.Warn("database ping failed", "err", err)
			failing = true
		case failing:
			slog.Info("database reachable again")
			failing = false
		}
	}
}

// dropNoise filters a known-noisy record. The genai SDK reports the read
// error of a stream it was asked to stop via the stdlib log package
// (log.Printf("Error %v")), which slog.SetDefault routes here as
// "Error context canceled" (or "Error " and the stop's cause, e.g.
// "stopped by the user") on every stopped Gemini response. The stop itself
// is logged by the stream handler ("turn", interrupted).
type dropNoise struct{ slog.Handler }

func (h dropNoise) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == "Error context canceled" || r.Message == "Error stopped by the user" {
		return nil
	}
	return h.Handler.Handle(ctx, r)
}

func (h dropNoise) WithAttrs(as []slog.Attr) slog.Handler { return dropNoise{h.Handler.WithAttrs(as)} }
func (h dropNoise) WithGroup(name string) slog.Handler    { return dropNoise{h.Handler.WithGroup(name)} }
