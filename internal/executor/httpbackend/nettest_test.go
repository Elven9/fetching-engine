package httpbackend

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	utls "github.com/refraction-networking/utls"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// TestJA4MatchesConfiguredBrowser is the opt-in network test (executor.md, Implementation
// Plan step 5). It needs the internet and is skipped unless FETCH_ENGINE_NETTEST=1:
//
//	FETCH_ENGINE_NETTEST=1 go test -run TestJA4MatchesConfiguredBrowser -v ./internal/executor/httpbackend/
//
// For each ClientHello it fetches https://tls.peet.ws/api/all, a public TLS echo service, and
// checks the JA4 fingerprint the service saw: TCP, TLS 1.3, SNI present, the cipher count of
// the uTLS spec (GREASE excluded) and h2 as the first ALPN value, e.g. "t13d15..h2_" for
// Chrome. The full JA4 is logged for comparison with the real browser's.
func TestJA4MatchesConfiguredBrowser(t *testing.T) {
	if os.Getenv("FETCH_ENGINE_NETTEST") != "1" {
		t.Skip("network test; set FETCH_ENGINE_NETTEST=1 to run")
	}
	for _, hello := range []string{profile.HelloChrome, profile.HelloFirefox} {
		t.Run(hello, func(t *testing.T) {
			b, err := New(Options{Hello: hello})
			if err != nil {
				t.Fatal(err)
			}
			defer b.CloseIdleConnections()
			opts := profile.BuiltinDefaults().HTTP
			opts.Timeout = 20 * time.Second
			resp, err := b.Fetch(t.Context(), executor.Request{URL: "https://tls.peet.ws/api/all", HTTP: &opts})
			if err != nil {
				t.Fatal(err)
			}
			var echo struct {
				HTTPVersion string `json:"http_version"`
				TLS         struct {
					JA4 string `json:"ja4"`
				} `json:"tls"`
			}
			if err := json.Unmarshal(resp.Body, &echo); err != nil {
				t.Fatalf("decode echo (%d): %v", resp.Target.Code, err)
			}
			t.Logf("%s: JA4 %s over %s", hello, echo.TLS.JA4, echo.HTTPVersion)

			spec, err := utls.UTLSIdToSpec(b.hello)
			if err != nil {
				t.Fatal(err)
			}
			ciphers := 0
			for _, c := range spec.CipherSuites {
				if c&0x0f0f != 0x0a0a {
					ciphers++
				}
			}
			prefix := fmt.Sprintf("t13d%02d", ciphers)
			ja4a, _, _ := strings.Cut(echo.TLS.JA4, "_")
			if !strings.HasPrefix(ja4a, prefix) || !strings.HasSuffix(ja4a, "h2") {
				t.Fatalf("JA4 %q, want a first part like %s..h2", echo.TLS.JA4, prefix)
			}
			if echo.HTTPVersion != "h2" {
				t.Fatalf("http_version = %q, want h2", echo.HTTPVersion)
			}
		})
	}
}
