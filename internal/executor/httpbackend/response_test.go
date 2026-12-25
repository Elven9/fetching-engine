package httpbackend

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

func respondingEnv(t *testing.T, h2 bool, h http.HandlerFunc) *env {
	t.Helper()
	e := newEnv(t)
	o := newTLSOrigin(t, h2, h)
	e.net.addHost(h2Host, h2IP, o.addr())
	return e
}

func TestTargetCarriesTheExactStatusCode(t *testing.T) {
	for _, tc := range []struct {
		code int
		want executor.TargetStatus
	}{
		{204, executor.TargetStatus{Class: executor.TargetOK, Code: 204}},
		{404, executor.TargetStatus{Class: executor.TargetClientError, Code: 404}},
		{503, executor.TargetStatus{Class: executor.TargetServerError, Code: 503}},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			e := respondingEnv(t, true, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.code) })

			resp, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/"})
			if err != nil {
				t.Fatalf("a %d is a response, got error %v", tc.code, err)
			}
			if resp.Target != tc.want {
				t.Fatalf("Target = %+v, want %+v", resp.Target, tc.want)
			}
		})
	}
}

func TestRawBodyAndContentTypeAreReturnedUntranscoded(t *testing.T) {
	raw := []byte{0x48, 0xe9, 0x6c, 0x6c, 0x6f, 0x00, 0xff} // Latin-1 bytes, not UTF-8
	e := respondingEnv(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=iso-8859-1")
		_, _ = w.Write(raw)
	})

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/"})

	if resp.ContentType != "text/html; charset=iso-8859-1" || string(resp.Body) != string(raw) {
		t.Fatalf("ContentType %q body %x", resp.ContentType, resp.Body)
	}
}

func TestBodyOverMaxBodyIsBodyTooLarge(t *testing.T) {
	for _, tc := range []struct {
		name    string
		h2      bool
		chunked bool
	}{
		{"h2 content-length", true, false},
		{"h2 streamed", true, true},
		{"http1 content-length", false, false},
		{"http1 chunked", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := respondingEnv(t, tc.h2, func(w http.ResponseWriter, r *http.Request) {
				if !tc.chunked {
					w.Header().Set("Content-Length", "101")
				}
				for range 101 {
					_, _ = io.WriteString(w, "x")
					if tc.chunked {
						w.(http.Flusher).Flush()
					}
				}
			})
			o := httpOpts()
			o.MaxBody = 100

			_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/", HTTP: o})

			wantClass(t, err, executor.ClassBodyTooLarge)
		})
	}
}

func TestBodyAtMaxBodyIsReturned(t *testing.T) {
	e := respondingEnv(t, false, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 100))
	})
	o := httpOpts()
	o.MaxBody = 100

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/", HTTP: o})

	if len(resp.Body) != 100 {
		t.Fatalf("body length %d", len(resp.Body))
	}
}

func TestRetryAfterIsReturned(t *testing.T) {
	e := respondingEnv(t, true, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
	})

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/"})

	if resp.RetryAfter != 120*time.Second {
		t.Fatalf("RetryAfter = %v", resp.RetryAfter)
	}
}

func TestRetryAfterForms(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		value string
		want  time.Duration
	}{
		{"", 0},
		{"0", 0},
		{"30", 30 * time.Second},
		{" 30 ", 30 * time.Second},
		{"-5", 0},
		{"soon", 0},
		{now.Add(90 * time.Second).Format(http.TimeFormat), 90 * time.Second},
		{now.Add(-time.Hour).Format(http.TimeFormat), 0},
		{"Fri, 25 Dec 2026 12:02:00 GMT", 2 * time.Minute},
		{"Friday, 25-Dec-26 12:02:00 GMT", 2 * time.Minute}, // RFC 850
		{"99999999999999999999", 0},
	} {
		t.Run(tc.value, func(t *testing.T) {
			if got := parseRetryAfter(tc.value, now); got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}
