package reader_test

// Contract test against a real Reader (executor.md, "Reader result contract"). It must pass on
// the Reader image before the pinned digest changes. It is skipped unless
// FETCH_ENGINE_READER_URL is set, and it needs the network (Reader fetches public targets).
//
// Run it against the test Reader on host ews, e.g. through an SSH tunnel:
//
//	ssh -N -L 3010:localhost:3010 ews &   # Reader's HTTP/1.1 port (jina-reader-deploy.md)
//	FETCH_ENGINE_READER_URL=http://localhost:3010 \
//	  go test -run TestContract -v ./internal/executor/reader/
//
// Targets default to public httpbin.org / example.com URLs and can be overridden:
//
//	FETCH_ENGINE_READER_TARGET_OK            https://example.com/
//	FETCH_ENGINE_READER_TARGET_404           https://httpbin.org/status/404
//	FETCH_ENGINE_READER_TARGET_500           https://httpbin.org/status/500
//	FETCH_ENGINE_READER_TARGET_REDIRECT      https://httpbin.org/redirect-to?url=https%3A%2F%2Fexample.com%2F
//	FETCH_ENGINE_READER_TARGET_REDIRECT_FINAL https://example.com/ (expected data.url)
//	FETCH_ENGINE_READER_TARGET_204           https://httpbin.org/status/204
//	FETCH_ENGINE_READER_TARGET_UNRESOLVABLE  https://no-such-host.invalid/
//	FETCH_ENGINE_READER_TARGET_SLOW          https://httpbin.org/delay/10 (fetched with timeout 3s)
//	FETCH_ENGINE_READER_TARGET_EMPTY         https://httpbin.org/bytes/0 (fetched with engine curl)
//	FETCH_ENGINE_READER_TARGET_PRIVATE       http://10.0.0.1/
//	FETCH_ENGINE_READER_TARGET_LOOPBACK      http://127.0.0.1/
//	FETCH_ENGINE_READER_TARGET_ECHO_COOKIES  https://httpbin.org/cookies (echoes request cookies)
//	FETCH_ENGINE_READER_TARGET_ECHO_HEADERS  https://httpbin.org/headers (echoes request headers)

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/executor/reader"
	"github.com/Elven9/fetch-engine/internal/profile"
)

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func TestContract(t *testing.T) {
	base := os.Getenv("FETCH_ENGINE_READER_URL")
	if base == "" {
		t.Skip("FETCH_ENGINE_READER_URL not set; skipping the Reader contract test")
	}
	backend := reader.New(base, nil, nil)

	type want struct {
		class    executor.Class // "" = a response
		target   executor.TargetStatus
		finalURL string // checked when set
		empty    bool   // body must be empty
	}
	ok := executor.TargetStatus{Class: executor.TargetOK}
	cases := []struct {
		name   string
		url    string
		engine string
		tmo    time.Duration
		want   want
	}{
		{name: "ok", url: envOr("FETCH_ENGINE_READER_TARGET_OK", "https://example.com/"),
			want: want{target: ok}},
		{name: "target 404", url: envOr("FETCH_ENGINE_READER_TARGET_404", "https://httpbin.org/status/404"),
			want: want{target: executor.TargetStatus{Class: executor.TargetClientError, Code: 404}}},
		{name: "target 500", url: envOr("FETCH_ENGINE_READER_TARGET_500", "https://httpbin.org/status/500"),
			want: want{target: executor.TargetStatus{Class: executor.TargetServerError, Code: 500}}},
		{name: "redirect with base final",
			url:  envOr("FETCH_ENGINE_READER_TARGET_REDIRECT", "https://httpbin.org/redirect-to?url=https%3A%2F%2Fexample.com%2F"),
			want: want{target: ok, finalURL: envOr("FETCH_ENGINE_READER_TARGET_REDIRECT_FINAL", "https://example.com/")}},
		{name: "target 204", url: envOr("FETCH_ENGINE_READER_TARGET_204", "https://httpbin.org/status/204"),
			want: want{target: ok, empty: true}},
		{name: "unresolvable domain", url: envOr("FETCH_ENGINE_READER_TARGET_UNRESOLVABLE", "https://no-such-host.invalid/"),
			want: want{class: executor.ClassTargetUnreachable}},
		{name: "browser target timeout", url: envOr("FETCH_ENGINE_READER_TARGET_SLOW", "https://httpbin.org/delay/10"),
			engine: "browser", tmo: 3 * time.Second, want: want{class: executor.ClassTargetTimeout}},
		{name: "curl target timeout", url: envOr("FETCH_ENGINE_READER_TARGET_SLOW", "https://httpbin.org/delay/10"),
			engine: "curl", tmo: 3 * time.Second, want: want{class: executor.ClassTargetTimeout}},
		{name: "empty file", url: envOr("FETCH_ENGINE_READER_TARGET_EMPTY", "https://httpbin.org/bytes/0"),
			engine: "curl", want: want{class: executor.ClassTargetUnreachable}},
		{name: "private IP", url: envOr("FETCH_ENGINE_READER_TARGET_PRIVATE", "http://10.0.0.1/"),
			want: want{class: executor.ClassTargetForbidden}},
		{name: "loopback", url: envOr("FETCH_ENGINE_READER_TARGET_LOOPBACK", "http://127.0.0.1/"),
			want: want{class: executor.ClassTargetForbidden}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := profile.BuiltinDefaults().Reader
			opts.Engine = tc.engine
			if tc.tmo > 0 {
				opts.Timeout = tc.tmo
			}
			resp, err := backend.Fetch(context.Background(), executor.Request{URL: tc.url, Method: "GET", Reader: &opts})
			if tc.want.class != "" {
				var xe *executor.Error
				if !errors.As(err, &xe) || xe.Class != tc.want.class {
					t.Fatalf("err = %v (response %+v), want class %s", err, resp, tc.want.class)
				}
				return
			}
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if resp.Target != tc.want.target {
				t.Errorf("Target = %+v, want %+v", resp.Target, tc.want.target)
			}
			if tc.want.finalURL != "" && resp.FinalURL != tc.want.finalURL {
				t.Errorf("FinalURL = %q, want %q", resp.FinalURL, tc.want.finalURL)
			}
			if tc.want.empty && len(resp.Body) != 0 {
				t.Errorf("Body = %q, want empty", resp.Body)
			}
			if !tc.want.empty && tc.want.target == ok && len(resp.Body) == 0 {
				t.Errorf("Body is empty, want content")
			}
		})
	}
}

// TestContractIdentityReachesTheTarget checks that identity cookies and headers sent to Reader
// arrive at the target, on both engines.
func TestContractIdentityReachesTheTarget(t *testing.T) {
	base := os.Getenv("FETCH_ENGINE_READER_URL")
	if base == "" {
		t.Skip("FETCH_ENGINE_READER_URL not set; skipping the Reader contract test")
	}
	backend := reader.New(base, nil, nil)
	id := executor.ResolvedIdentity{
		Cookies: []*http.Cookie{{Name: "fe_sess", Value: "abc123"}, {Name: "fe_lang", Value: "zh"}},
		Headers: http.Header{"X-Fe-Token": {"tok-xyz"}},
	}
	for _, engine := range []string{"curl", "browser"} {
		for _, tc := range []struct {
			name, url string
			want      []string
		}{
			{"cookies", envOr("FETCH_ENGINE_READER_TARGET_ECHO_COOKIES", "https://httpbin.org/cookies"), []string{"fe_sess", "abc123", "fe_lang"}},
			{"headers", envOr("FETCH_ENGINE_READER_TARGET_ECHO_HEADERS", "https://httpbin.org/headers"), []string{"X-Fe-Token", "tok-xyz"}},
		} {
			t.Run(engine+" "+tc.name, func(t *testing.T) {
				opts := profile.BuiltinDefaults().Reader
				opts.Engine = engine
				resp, err := backend.Fetch(context.Background(), executor.Request{URL: tc.url, Method: "GET", Identity: id, Reader: &opts})
				if err != nil {
					t.Fatalf("Fetch: %v", err)
				}
				for _, w := range tc.want {
					if !strings.Contains(string(resp.Body), w) {
						t.Errorf("body does not contain %q: %s", w, resp.Body)
					}
				}
			})
		}
	}
}

// TestContractEveryRespondWithReturnsABody checks that the body is found for each respondWith.
func TestContractEveryRespondWithReturnsABody(t *testing.T) {
	base := os.Getenv("FETCH_ENGINE_READER_URL")
	if base == "" {
		t.Skip("FETCH_ENGINE_READER_URL not set; skipping the Reader contract test")
	}
	backend := reader.New(base, nil, nil)
	for _, rw := range []string{"markdown", "html", "text"} {
		t.Run(rw, func(t *testing.T) {
			opts := profile.BuiltinDefaults().Reader
			opts.RespondWith = rw
			resp, err := backend.Fetch(context.Background(), executor.Request{
				URL: envOr("FETCH_ENGINE_READER_TARGET_OK", "https://example.com/"), Method: "GET", Reader: &opts,
			})
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if len(resp.Body) == 0 {
				t.Error("Body is empty, want content")
			}
		})
	}
}
