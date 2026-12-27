// Package app wires the v0.1 server together (v0.1-design.md, Architecture): it reads the
// profile file and the secrets file once, resolves identities, builds the backends, the
// Executor, the Scheduler, Admission, the blob store and the API server, serves until its
// context ends, and then shuts everything down in order.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/Elven9/fetch-engine/internal/admission"
	"github.com/Elven9/fetch-engine/internal/api"
	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/executor/httpbackend"
	"github.com/Elven9/fetch-engine/internal/executor/reader"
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
	// DefaultDrainTimeout bounds how long in-flight requests may finish during shutdown.
	DefaultDrainTimeout = 30 * time.Second
	// schedulerCloseTimeout bounds the wait for running attempts after the API drain.
	schedulerCloseTimeout = 5 * time.Second
)

// Config is the server's startup configuration.
type Config struct {
	Listen       string        // listen address; "" = DefaultListen
	ProfileFile  string        // optional; "" = built-in defaults only (as an empty profile file)
	SecretsFile  string        // optional; "" = no secrets (any secret:// reference fails startup)
	ReaderURL    string        // required; base URL of the Jina Reader
	BlobRoot     string        // required; root directory of the filesystem blob store
	Token        string        // optional static bearer token; "" = no authentication
	DrainTimeout time.Duration // 0 = DefaultDrainTimeout
	Logger       *slog.Logger  // nil = discard
	LogLevel     slog.Level    // used by cmd/server to build Logger; debug enables the lease log
	Version      string        // build version, set by cmd/server from the linker ("dev" if unset)
	Revision     string        // build revision (git SHA), set by cmd/server ("unknown" if unset)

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
// failures (configuration, profile file, secrets, identities, blob store, listener) are
// returned before anything listens. ready, when not nil, is called with the listen address
// once the server accepts connections. Run returns nil after a clean shutdown.
func Run(ctx context.Context, cfg Config, ready func(addr net.Addr)) error {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("startup: %w", err)
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if cfg.DrainTimeout == 0 {
		cfg.DrainTimeout = DefaultDrainTimeout
	}

	c, err := build(cfg, log)
	if err != nil {
		return fmt.Errorf("startup: %w", err)
	}

	l, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		c.close(log)
		return fmt.Errorf("startup: listen: %w", err)
	}
	log.Info("listening", "addr", l.Addr().String(), "auth", cfg.Token != "")
	if ready != nil {
		ready(l.Addr())
	}

	served := make(chan error, 1)
	go func() { served <- c.server.Serve(l) }()

	var serveErr error
	select {
	case <-ctx.Done():
		log.Info("shutting down", "drain_timeout", cfg.DrainTimeout.String())
	case serveErr = <-served:
		// Serve only returns early on a listener failure.
		log.Error("server stopped", "error", serveErr)
	}

	dctx, cancel := context.WithTimeout(context.Background(), cfg.DrainTimeout)
	if err := c.server.Shutdown(dctx); err != nil {
		log.Warn("drain ended before every request finished", "error", err)
	}
	cancel()
	if serveErr == nil {
		serveErr = <-served
	}
	c.close(log)
	if serveErr != nil {
		return fmt.Errorf("serve: %w", serveErr)
	}
	log.Info("stopped")
	return nil
}

// components are the long-lived parts that need closing.
type components struct {
	server    *api.Server
	scheduler scheduler.Scheduler
	http      *httpbackend.Backend
	reader    *http.Transport
}

// build reads the configuration files and builds every component. Errors never contain
// secret values: the profile and secrets loaders and the identity resolution name keys and
// references only.
func build(cfg Config, log *slog.Logger) (*components, error) {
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
	rb := reader.New(cfg.ReaderURL, &http.Client{Transport: rt}, nil)

	x := &executor.Executor{
		Backends: map[executor.BackendKind]executor.Backend{
			executor.BackendHTTP:   hb,
			executor.BackendReader: rb,
		},
		Identity: ids,
	}
	sched := scheduler.New(pcfg.Engine, x, scheduler.RealClock(), nil, nil)
	srv := api.New(api.Config{
		Admission: admission.New(pcfg),
		Scheduler: sched,
		Blobs:     store,
		Token:     cfg.Token,
		Logger:    log,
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
	return &components{server: srv, scheduler: sched, http: hb, reader: rt}, nil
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
