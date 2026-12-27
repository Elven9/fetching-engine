package app

import (
	"flag"
	"fmt"
	"io"
	"time"
)

// Environment variables read by ConfigFromArgs. Each flag falls back to its variable; the
// token is read only from the environment (api-server.md, Authentication).
const (
	EnvListen       = "FETCH_ENGINE_LISTEN"
	EnvProfileFile  = "FETCH_ENGINE_PROFILE_FILE"
	EnvSecretsFile  = "FETCH_ENGINE_SECRETS_FILE"
	EnvReaderURL    = "FETCH_ENGINE_READER_URL"
	EnvBlobRoot     = "FETCH_ENGINE_BLOB_ROOT"
	EnvDrainTimeout = "FETCH_ENGINE_DRAIN_TIMEOUT"
	EnvToken        = "FETCH_ENGINE_TOKEN"
	EnvLogLevel     = "FETCH_ENGINE_LOG_LEVEL"
	EnvOpsListen    = "FETCH_ENGINE_OPS_LISTEN"
)

// ConfigFromArgs builds a Config from command-line flags, falling back to environment
// variables (looked up with getenv) and then to the defaults. A flag beats its variable.
// Usage and parse errors are written to out. Logger and the HTTP overrides are left unset.
func ConfigFromArgs(args []string, getenv func(string) string, out io.Writer) (Config, error) {
	env := func(key, def string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return def
	}
	drainDefault := DefaultDrainTimeout
	if v := getenv(EnvDrainTimeout); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", EnvDrainTimeout, err)
		}
		drainDefault = d
	}

	var cfg Config
	fs := flag.NewFlagSet("fetch-engine", flag.ContinueOnError)
	fs.SetOutput(out)
	fs.StringVar(&cfg.Listen, "listen", env(EnvListen, DefaultListen), "listen address (env "+EnvListen+")")
	fs.StringVar(&cfg.OpsListen, "ops-listen", env(EnvOpsListen, DefaultOpsListen), "ops listener address (/metrics, /healthz), \""+OpsListenOff+"\" disables it (env "+EnvOpsListen+")")
	fs.StringVar(&cfg.ProfileFile, "profile-file", env(EnvProfileFile, ""), "profile file (YAML); empty = built-in defaults (env "+EnvProfileFile+")")
	fs.StringVar(&cfg.SecretsFile, "secrets-file", env(EnvSecretsFile, ""), "secrets file (key=value lines); empty = none (env "+EnvSecretsFile+")")
	fs.StringVar(&cfg.ReaderURL, "reader-url", env(EnvReaderURL, ""), "Jina Reader base URL, required (env "+EnvReaderURL+")")
	fs.StringVar(&cfg.BlobRoot, "blob-root", env(EnvBlobRoot, ""), "blob store root directory, required (env "+EnvBlobRoot+")")
	fs.DurationVar(&cfg.DrainTimeout, "drain-timeout", drainDefault, "how long in-flight requests may finish on shutdown (env "+EnvDrainTimeout+")")
	logLevel := fs.String("log-level", env(EnvLogLevel, "info"), "log level: debug, info, warn or error; debug also logs leases held too long (env "+EnvLogLevel+")")
	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if err := cfg.LogLevel.UnmarshalText([]byte(*logLevel)); err != nil {
		return Config{}, fmt.Errorf("log level: %w", err)
	}
	if fs.NArg() > 0 {
		return Config{}, fmt.Errorf("unexpected arguments: %v", fs.Args())
	}
	cfg.Token = getenv(EnvToken)
	return cfg, nil
}
