package app

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func envOf(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestConfigDefaultsToLocalhostAndThirtySecondDrain(t *testing.T) {
	cfg, err := ConfigFromArgs(nil, envOf(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:8080" || cfg.DrainTimeout != 30*time.Second {
		t.Errorf("listen %q, drain %v", cfg.Listen, cfg.DrainTimeout)
	}
}

func TestConfigFallsBackToEnvironment(t *testing.T) {
	cfg, err := ConfigFromArgs(nil, envOf(map[string]string{
		EnvListen:       "127.0.0.1:9000",
		EnvProfileFile:  "/etc/p.yaml",
		EnvSecretsFile:  "/run/secrets/s.env",
		EnvReaderURL:    "http://reader:3000",
		EnvBlobRoot:     "/var/lib/blobs",
		EnvDrainTimeout: "5s",
		EnvToken:        "tok",
	}), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	want := Config{
		Listen: "127.0.0.1:9000", ProfileFile: "/etc/p.yaml", SecretsFile: "/run/secrets/s.env",
		ReaderURL: "http://reader:3000", BlobRoot: "/var/lib/blobs", DrainTimeout: 5 * time.Second,
		Token: "tok",
	}
	if cfg.Listen != want.Listen || cfg.ProfileFile != want.ProfileFile || cfg.SecretsFile != want.SecretsFile ||
		cfg.ReaderURL != want.ReaderURL || cfg.BlobRoot != want.BlobRoot || cfg.DrainTimeout != want.DrainTimeout ||
		cfg.Token != want.Token {
		t.Errorf("got %+v, want %+v", cfg, want)
	}
}

func TestFlagsOverrideEnvironment(t *testing.T) {
	cfg, err := ConfigFromArgs(
		[]string{"-listen", "127.0.0.1:7000", "-reader-url", "http://flag:1", "-drain-timeout", "1m"},
		envOf(map[string]string{EnvListen: "127.0.0.1:9000", EnvReaderURL: "http://env:1", EnvDrainTimeout: "5s"}),
		io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:7000" || cfg.ReaderURL != "http://flag:1" || cfg.DrainTimeout != time.Minute {
		t.Errorf("got %+v", cfg)
	}
}

func TestLogLevelDefaultsToInfoAndCanBeSetToDebug(t *testing.T) {
	cfg, err := ConfigFromArgs(nil, envOf(nil), io.Discard)
	if err != nil || cfg.LogLevel != slog.LevelInfo {
		t.Fatalf("default level %v, err %v", cfg.LogLevel, err)
	}
	cfg, err = ConfigFromArgs(nil, envOf(map[string]string{EnvLogLevel: "debug"}), io.Discard)
	if err != nil || cfg.LogLevel != slog.LevelDebug {
		t.Fatalf("env level %v, err %v", cfg.LogLevel, err)
	}
	cfg, err = ConfigFromArgs([]string{"-log-level", "warn"}, envOf(map[string]string{EnvLogLevel: "debug"}), io.Discard)
	if err != nil || cfg.LogLevel != slog.LevelWarn {
		t.Fatalf("flag level %v, err %v", cfg.LogLevel, err)
	}
}

func TestInvalidLogLevelIsAnError(t *testing.T) {
	if _, err := ConfigFromArgs([]string{"-log-level", "loud"}, envOf(nil), io.Discard); err == nil {
		t.Error("invalid log level was accepted")
	}
}

func TestOpsListenDefaultsToLocalhost9464(t *testing.T) {
	cfg, err := ConfigFromArgs(nil, envOf(nil), io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OpsListen != "127.0.0.1:9464" {
		t.Errorf("ops listen %q", cfg.OpsListen)
	}
}

func TestOpsListenFallsBackToEnvironmentAndFlagWins(t *testing.T) {
	cfg, err := ConfigFromArgs(nil, envOf(map[string]string{EnvOpsListen: ":9464"}), io.Discard)
	if err != nil || cfg.OpsListen != ":9464" {
		t.Fatalf("env ops listen %q, err %v", cfg.OpsListen, err)
	}
	cfg, err = ConfigFromArgs([]string{"-ops-listen", "off"}, envOf(map[string]string{EnvOpsListen: ":9464"}), io.Discard)
	if err != nil || cfg.OpsListen != OpsListenOff {
		t.Fatalf("flag ops listen %q, err %v", cfg.OpsListen, err)
	}
}

func TestTokenHasNoFlag(t *testing.T) {
	if _, err := ConfigFromArgs([]string{"-token", "x"}, envOf(nil), io.Discard); err == nil {
		t.Error("-token was accepted; the token must come only from the environment")
	}
}

func TestInvalidDrainTimeoutInEnvironmentIsAnError(t *testing.T) {
	if _, err := ConfigFromArgs(nil, envOf(map[string]string{EnvDrainTimeout: "soon"}), io.Discard); err == nil {
		t.Error("invalid drain timeout was accepted")
	}
}
