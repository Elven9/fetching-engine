package app

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestOpsListenerServesMetricsAndHealthz(t *testing.T) {
	srv := start(t, baseConfig(t))

	status, body := srv.getOps(t, "/metrics")
	if status != http.StatusOK {
		t.Fatalf("GET /metrics: status %d", status)
	}
	for _, want := range []string{
		"fetch_engine_build_info{",
		`version="dev"`,
		"fetch_engine_admissions_total{",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/metrics does not contain %q", want)
		}
	}
	if status, body := srv.getOps(t, "/healthz"); status != http.StatusOK || string(body) != "ok" {
		t.Errorf("GET /healthz: status %d, body %q", status, body)
	}
}

func TestMetricsAreNotServedOnTheAPIListener(t *testing.T) {
	srv := start(t, baseConfig(t))

	if status, _ := srv.get(t, "/metrics"); status != http.StatusNotFound {
		t.Errorf("GET /metrics on the API listener: status %d, want 404", status)
	}
}

func TestHealthzIsUnavailableDuringTheDrainWhileScrapesStillWork(t *testing.T) {
	hit := make(chan struct{}, 1)
	release := make(chan struct{})
	cfg := baseConfig(t)
	cfg.DrainTimeout = 10 * time.Second
	cfg.HTTP = newOrigin(t, func(w http.ResponseWriter, _ *http.Request) {
		hit <- struct{}{}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	})
	srv := start(t, cfg)
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()

	fetched := make(chan int, 1)
	go func() {
		resp, err := http.Post(srv.base+"/v1/fetch", "application/json",
			strings.NewReader(`{"url":"https://api.example.com/slow.json"}`))
		if err != nil {
			fetched <- 0
			return
		}
		_ = resp.Body.Close()
		fetched <- resp.StatusCode
	}()
	<-hit
	srv.stop()

	deadline := time.Now().Add(5 * time.Second)
	for {
		status, body := srv.getOps(t, "/healthz")
		if status == http.StatusServiceUnavailable && string(body) == "draining" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET /healthz during the drain: status %d, body %q, want 503 \"draining\"", status, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if status, _ := srv.getOps(t, "/metrics"); status != http.StatusOK {
		t.Errorf("GET /metrics during the drain: status %d, want 200", status)
	}

	close(release)
	if status := <-fetched; status != http.StatusOK {
		t.Errorf("in-flight fetch: status %d, want 200", status)
	}
	if err := srv.wait(t); err != nil {
		t.Fatalf("Run returned %v, want nil", err)
	}
	if c, err := net.DialTimeout("tcp", srv.opsAddr.String(), time.Second); err == nil {
		_ = c.Close()
		t.Errorf("ops listener on %s still accepts connections after Run returned", srv.opsAddr)
	}
}

func TestOpsListenerOffStartsNoOpsListener(t *testing.T) {
	cfg := baseConfig(t)
	cfg.OpsListen = OpsListenOff
	logs := captureLogs(&cfg, slog.LevelInfo)

	srv := start(t, cfg)

	if srv.opsAddr != nil {
		t.Errorf("ops address %v, want none", srv.opsAddr)
	}
	if got := logs.find(t, "listening")["ops_addr"]; got != "off" {
		t.Errorf("listening ops_addr = %v, want \"off\"", got)
	}
}

func TestStartupFailsWhenTheOpsAddressIsInUse(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	cfg := baseConfig(t)
	cfg.OpsListen = busy.Addr().String()

	err = startFails(t, cfg)

	if !strings.Contains(err.Error(), "ops listen") {
		t.Errorf("error %q does not name the ops listener", err)
	}
}

func TestListeningLineCarriesAddressesAuthAndBuildInfo(t *testing.T) {
	cfg := baseConfig(t)
	cfg.Token = "tok"
	cfg.Version, cfg.Revision = "0.2.0", "abc123"
	logs := captureLogs(&cfg, slog.LevelInfo)

	srv := start(t, cfg)

	line := logs.find(t, "listening")
	want := map[string]any{
		"component": "app",
		"addr":      srv.addr.String(),
		"ops_addr":  srv.opsAddr.String(),
		"auth":      true,
		"version":   "0.2.0",
		"revision":  "abc123",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("listening %s = %v, want %v", k, line[k], v)
		}
	}
}

func TestShutdownLinesCarryTheDrainTimeoutInMilliseconds(t *testing.T) {
	cfg := baseConfig(t)
	cfg.DrainTimeout = 1500 * time.Millisecond
	logs := captureLogs(&cfg, slog.LevelInfo)
	srv := start(t, cfg)

	srv.stop()
	if err := srv.wait(t); err != nil {
		t.Fatalf("Run returned %v", err)
	}

	line := logs.find(t, "shutting down")
	if line["component"] != "app" || line["drain_timeout_ms"] != float64(1500) {
		t.Errorf("shutting down line %v, want component app and drain_timeout_ms 1500", line)
	}
	if logs.find(t, "stopped")["component"] != "app" {
		t.Error("stopped line is not on component app")
	}
}
