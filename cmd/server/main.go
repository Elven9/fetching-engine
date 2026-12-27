// Command server runs the fetch engine's API server. Configuration comes from flags with
// environment fallbacks; see internal/app and the README.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/Elven9/fetch-engine/internal/app"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "healthcheck" {
		os.Exit(healthcheck(os.Getenv, &http.Client{Timeout: healthcheckTimeout}, os.Stderr))
	}
	if isVersionFlag(args) {
		printVersion(os.Stdout)
		return
	}
	cfg, err := app.ConfigFromArgs(args, os.Getenv, os.Stderr)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)
	// The lines main writes itself belong to the app component (logging.md, Standard Fields).
	appLog := logger.With("component", "app")
	if err != nil {
		appLog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	cfg.Logger = logger // Run adds each component's "component" field
	cfg.Version, cfg.Revision = version, revision

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err = app.Run(ctx, cfg, nil)
	stop()
	if err != nil {
		appLog.Error("server failed", "error", err)
		os.Exit(1)
	}
}
