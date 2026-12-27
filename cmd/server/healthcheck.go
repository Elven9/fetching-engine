package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/Elven9/fetch-engine/internal/app"
)

// healthcheckTimeout bounds the whole /healthz request of the healthcheck subcommand.
const healthcheckTimeout = 2 * time.Second

// healthcheck runs "fetch-engine healthcheck" (build-deploy.md, Healthcheck Subcommand): it
// GETs /healthz on the ops listener named by FETCH_ENGINE_OPS_LISTEN (looked up with getenv,
// default app.DefaultOpsListen) and returns the exit code: 0 on 200, else 1 after writing the
// reason to stderr. It needs no other configuration.
func healthcheck(getenv func(string) string, client *http.Client, stderr io.Writer) int {
	addr := getenv(app.EnvOpsListen)
	if addr == "" {
		addr = app.DefaultOpsListen
	}
	if addr == "off" {
		fmt.Fprintln(stderr, "ops listener disabled")
		return 1
	}
	u, err := healthURL(addr)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	resp, err := client.Get(u)
	if err != nil {
		fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return 1
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(stderr, "healthcheck: %s\n", resp.Status)
		return 1
	}
	return 0
}

// healthURL returns the /healthz URL for an ops listen address. An empty or wildcard host
// ("", "0.0.0.0", "::") is replaced by 127.0.0.1, since a listener on every interface is
// reachable there.
func healthURL(addr string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("ops listen address %q: %w", addr, err)
	}
	if port == "" {
		return "", fmt.Errorf("ops listen address %q: %w", addr, errors.New("missing port"))
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}
