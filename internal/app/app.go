// Package app wires the server together (v0.1-design.md, Architecture): it reads the profile
// file and the secrets file once, resolves identities, builds the backends, the Executor, the
// Scheduler, Admission, the blob store, the metrics and the API server, serves the API and the
// ops listener (metrics.md, Ops Listener) until its context ends, and then shuts everything
// down in order. Each component logs on its own logger with a "component" field (logging.md,
// Standard Fields).
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/api"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/executor/httpbackend"
	"github.com/Elven9/fetch-engine/internal/executor/reader"
	"github.com/Elven9/fetch-engine/internal/metrics"
	"github.com/Elven9/fetch-engine/internal/ops"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/scheduler"
)

const (
	// DefaultListen is the default listen address: localhost only (api-server.md,
	// Authentication).
	DefaultListen = "127.0.0.1:8080"
	// DefaultOpsListen is the default address of the ops listener (/metrics, /healthz):
	// localhost only (metrics.md, Ops Listener).
	DefaultOpsListen = "127.0.0.1:9464"
	// OpsListenOff as the ops listen address disables the ops listener.
	OpsListenOff = "off"
	// DefaultDrainTimeout bounds how long in-flight requests may finish during shutdown.
	DefaultDrainTimeout = 30 * time.Second
	// schedulerCloseTimeout bounds the wait for running attempts after the API drain.
	schedulerCloseTimeout = 5 * time.Second
	// opsReadHeaderTimeout matches the API server's ReadHeaderTimeout.
	opsReadHeaderTimeout = 10 * time.Second
	// opsCloseTimeout bounds the wait for in-flight scrapes when the ops listener closes.
	opsCloseTimeout = 5 * time.Second
)

// Config is the server's startup configuration.
type Config struct {
	Listen       string        // listen address; "" = DefaultListen
	OpsListen    string        // ops listener address (/metrics, /healthz); "" = DefaultOpsListen, OpsListenOff = disabled
	ProfileFile  string        // optional; "" = built-in defaults only (as an empty profile file)
	SecretsFile  string        // optional; "" = no secrets (any secret:// reference fails startup)
	ReaderURL    string        // required; base URL of the Jina Reader
	BlobRoot     string        // required; root directory of the filesystem blob store
	Token        string        // optional static bearer token; "" = no authentication
	DrainTimeout time.Duration // 0 = DefaultDrainTimeout
	Logger       *slog.Logger  // root logger, nil = discard; each component adds its "component" field
	LogLevel     slog.Level    // used by cmd/server to build Logger; debug enables the lease log
	Version      string        // build version, set by cmd/server from the linker; "" = "dev"
	Revision     string        // build revision (git SHA), set by cmd/server; "" = "unknown"

	// HTTP overrides the HTTP backend's RootCAs, Dial and Resolver. Meant for tests; the zero
	// value uses the system roots, net.Dialer and net.DefaultResolver. Hello is ignored: it
	// always comes from the profile file's engine.tls.hello.
	HTTP httpbackend.Options
}

func (c Config) validate() error {
	if c.ReaderURL == "" {
		return errors.New("reader URL is required")
	}
	u, err := url.Parse(c.ReaderURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("reader URL %q: must be an absolute http or https URL", c.ReaderURL)
	}
	if c.BlobRoot == "" {
		return errors.New("blob root is required")
	}
	if c.DrainTimeout < 0 {
		return errors.New("drain timeout must not be negative")
	}
	return nil
}

// Run starts the server and serves until ctx ends, then drains and shuts down. Startup
// failures (configuration, profile file, secrets, identities, blob store, either listener) are
// returned before anything is served: both the API and the ops listener are bound before
// either serves. ready, when not nil, is called once both accept connections, with the API
// address and the ops address (nil when the ops listener is off). Run returns nil after a
// clean shutdown, and an error when a listener failed while serving.
func Run(ctx context.Context, cfg Config, ready func(addr, opsAddr net.Addr)) error {
	root := cfg.Logger
	if root == nil {
		root = slog.New(slog.DiscardHandler)
	}
	log := root.With("component", "app")
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("startup: %w", err)
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if cfg.OpsListen == "" {
		cfg.OpsListen = DefaultOpsListen
	}
	if cfg.DrainTimeout == 0 {
		cfg.DrainTimeout = DefaultDrainTimeout
	}
	if cfg.Version == "" {
		cfg.Version = "dev"
	}
	if cfg.Revision == "" {
		cfg.Revision = "unknown"
	}

	c, err := build(cfg, root)
	if err != nil {
		return fmt.Errorf("startup: %w", err)
	}

	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		c.close(log)
		return fmt.Errorf("startup: listen: %w", err)
	}
	var (
		ol      net.Listener
		opsAddr net.Addr
		opsName = OpsListenOff
	)
	if cfg.OpsListen != OpsListenOff {
		ol, err = net.Listen("tcp", cfg.OpsListen)
		if err != nil {
			_ = l.Close()
			c.close(log)
			return fmt.Errorf("startup: ops listen: %w", err)
		}
		opsAddr, opsName = ol.Addr(), ol.Addr().String()
	}

	// draining flips when shutdown starts, so /healthz answers 503 for the whole drain.
	var draining atomic.Bool
	opsLog := root.With("component", "ops")
	opsSrv := &http.Server{
		Handler:           ops.Handler(c.metrics.Handler(), draining.Load),
		ReadHeaderTimeout: opsReadHeaderTimeout,
		ErrorLog:          slog.NewLogLogger(opsLog.Handler(), slog.LevelWarn),
	}

	log.Info("listening",
		"addr", l.Addr().String(),
		"ops_addr", opsName,
		"auth", cfg.Token != "",
		"version", cfg.Version,
		"revision", cfg.Revision,
	)
	served := make(chan error, 1)
	go func() { served <- c.server.Serve(l) }()
	opsServed := make(chan error, 1)
	if ol != nil {
		go func() {
			err := opsSrv.Serve(ol)
			if errors.Is(err, http.ErrServerClosed) {
				err = nil
			}
			opsServed <- err
		}()
	}
	if ready != nil {
		ready(l.Addr(), opsAddr)
	}

	// A listener failure while serving (API or ops) is reported as "server stopped" and shuts
	// the server down like a cancelled context, and Run then returns the error.
	var serveErr, opsErr error
	apiDone, opsDone := false, false
	select {
	case <-ctx.Done():
		draining.Store(true)
		log.Info("shutting down", "drain_timeout_ms", cfg.DrainTimeout.Milliseconds())
	case serveErr = <-served:
		// Serve only returns early on a listener failure.
		apiDone = true
		draining.Store(true)
		log.Error("server stopped", "error", serveErr)
	case opsErr = <-opsServed:
		opsDone = true
		draining.Store(true)
		log.Error("server stopped", "error", fmt.Errorf("ops listener: %w", opsErr))
	}

	dctx, cancel := context.WithTimeout(context.Background(), cfg.DrainTimeout)
	if err := c.server.Shutdown(dctx); err != nil {
		log.Warn("drain ended before every request finished", "error", err)
	}
	cancel()
	if !apiDone {
		serveErr = <-served
	}
	c.close(log)

	// The ops listener closes last, so scrapes work during the whole drain.
	if ol != nil {
		octx, cancel := context.WithTimeout(context.Background(), opsCloseTimeout)
		if err := opsSrv.Shutdown(octx); err != nil {
			_ = opsSrv.Close()
		}
		cancel()
		if !opsDone {
			opsErr = <-opsServed
		}
	}
	switch {
	case serveErr != nil:
		return fmt.Errorf("serve: %w", serveErr)
	case opsErr != nil:
		return fmt.Errorf("serve: ops listener: %w", opsErr)
	}
	log.Info("stopped")
	return nil
}

// components are the long-lived parts that need closing.
type components struct {
	server    *api.Server
	scheduler scheduler.Scheduler
	metrics   *metrics.Metrics
	http      *httpbackend.Backend
	reader    *http.Transport
}

// build reads the configuration files and builds every component, each with its component
// logger derived from root. Errors never contain secret values: the profile and secrets
// loaders and the identity resolution name keys and references only.
func build(cfg Config, root *slog.Logger) (*components, error) {
	log := root.With("component", "app")
	pcfg, err := loadProfile(cfg.ProfileFile)
	if err != nil {
		return nil, err
	}
	secrets, err := executor.LoadSecrets(cfg.SecretsFile)
	if err != nil {
		return nil, err
	}
	ids, err := executor.NewIdentityProvider(pcfg.Identities, secrets)
	if err != nil {
		return nil, fmt.Errorf("resolve identities: %w", err)
	}
	store, err := blob.NewFS(cfg.BlobRoot)
	if err != nil {
		return nil, err
	}

	hopts := cfg.HTTP
	hopts.Hello = pcfg.Engine.TLS.Hello
	hb, err := httpbackend.New(hopts)
	if err != nil {
		return nil, err
	}
	// The Reader hop is plain net/http over the internal network (executor.md, Reader adapter
	// connection). Its own transport lets shutdown close its idle connections.
	rt := http.DefaultTransport.(*http.Transport).Clone()
	rb := reader.New(cfg.ReaderURL, &http.Client{Transport: rt}, root.With("component", "reader"))

	x := &executor.Executor{
		Backends: map[executor.BackendKind]executor.Backend{
			executor.BackendHTTP:   hb,
			executor.BackendReader: rb,
		},
		Identity: ids,
	}
	m := metrics.New(metrics.BuildInfo{Version: cfg.Version, Revision: cfg.Revision, GoVersion: runtime.Version()})
	m.SetLogger(root.With("component", "metrics"))
	// The scheduler logger shares the root handler, so -log-level debug turns on its lease log.
	sched := scheduler.New(pcfg.Engine, x, scheduler.RealClock(), m.Scheduler(), root.With("component", "scheduler"))
	if local, ok := sched.(*scheduler.Local); ok {
		m.GaugesFrom(local.Gauges)
	}
	srv := api.New(api.Config{
		Admission: admission.New(pcfg),
		Scheduler: sched,
		Blobs:     store,
		Token:     cfg.Token,
		Logger:    root.With("component", "api"),
		Observer:  m.API(),
	})
	log.Info("configuration loaded",
		"profile_file", cfg.ProfileFile,
		"profiles", len(pcfg.Profiles),
		"identities", len(pcfg.Identities),
		"secrets_file", cfg.SecretsFile,
		"secrets", len(secrets),
		"tls_hello", hopts.Hello,
		"reader_url", cfg.ReaderURL,
		"blob_root", cfg.BlobRoot,
	)
	return &components{server: srv, scheduler: sched, metrics: m, http: hb, reader: rt}, nil
}

// loadProfile reads the profile file, or gives the built-in defaults when path is "".
func loadProfile(path string) (*profile.Config, error) {
	if path == "" {
		return profile.Parse(nil)
	}
	return profile.Load(path)
}

// close stops the Scheduler (bounded) and closes idle backend connections. The API server
// must already be shut down.
func (c *components) close(log *slog.Logger) {
	ctx, cancel := context.WithTimeout(context.Background(), schedulerCloseTimeout)
	defer cancel()
	if err := c.scheduler.Close(ctx); err != nil {
		log.Warn("scheduler did not finish its running attempts", "error", err)
	}
	c.http.CloseIdleConnections()
	c.reader.CloseIdleConnections()
}
