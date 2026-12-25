package httpbackend

import (
	"net/http"
	"testing"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// sent returns the request header the origin received for req.
func sent(t *testing.T, req executor.Request) http.Header {
	t.Helper()
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, okHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())
	req.URL = "https://" + h2Host + "/"
	e.mustFetch(req)
	return rec.last(t).header
}

func TestIdentityHeadersWinOverCallerHeaders(t *testing.T) {
	h := sent(t, executor.Request{
		Header:   http.Header{"X-Token": {"caller"}, "X-Caller": {"kept"}},
		Identity: executor.ResolvedIdentity{Headers: http.Header{"X-Token": {"identity"}}},
	})

	if got := h.Values("X-Token"); len(got) != 1 || got[0] != "identity" {
		t.Fatalf("X-Token = %q, want [identity]", got)
	}
	if h.Get("X-Caller") != "kept" {
		t.Fatalf("caller header lost: %v", h)
	}
}

func TestIdentityCookiesBecomeTheCookieHeader(t *testing.T) {
	h := sent(t, executor.Request{Identity: executor.ResolvedIdentity{Cookies: []*http.Cookie{
		{Name: "a", Value: "1"}, {Name: "b", Value: "x=y"},
	}}})

	if got := h.Get("Cookie"); got != "a=1; b=x=y" {
		t.Fatalf("Cookie = %q", got)
	}
}

func TestIdentityUserAgentIsSent(t *testing.T) {
	h := sent(t, executor.Request{
		Header:   http.Header{"User-Agent": {"caller"}},
		Identity: executor.ResolvedIdentity{UserAgent: "identity-ua"},
	})

	if got := h.Get("User-Agent"); got != "identity-ua" {
		t.Fatalf("User-Agent = %q", got)
	}
}

func TestProfileUserAgentIsSentWithoutIdentityUserAgent(t *testing.T) {
	h := sent(t, executor.Request{})

	if got := h.Get("User-Agent"); got != profile.ChromeUserAgent {
		t.Fatalf("User-Agent = %q, want the profile default", got)
	}
}

func TestCallerUserAgentBeatsProfileDefault(t *testing.T) {
	h := sent(t, executor.Request{Header: http.Header{"User-Agent": {"caller-ua"}}})

	if got := h.Get("User-Agent"); got != "caller-ua" {
		t.Fatalf("User-Agent = %q", got)
	}
}

func TestLocaleSetsAcceptLanguageWhenAbsent(t *testing.T) {
	h := sent(t, executor.Request{Identity: executor.ResolvedIdentity{Locale: "zh-TW"}})

	if got := h.Get("Accept-Language"); got != "zh-TW" {
		t.Fatalf("Accept-Language = %q", got)
	}
}

func TestLocaleDoesNotOverrideAcceptLanguage(t *testing.T) {
	h := sent(t, executor.Request{
		Header:   http.Header{"Accept-Language": {"en"}},
		Identity: executor.ResolvedIdentity{Locale: "zh-TW"},
	})

	if got := h.Get("Accept-Language"); got != "en" {
		t.Fatalf("Accept-Language = %q", got)
	}
}

func TestRequestMethodAndBodyAreSent(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, false, okHandler(rec))
	e.net.addHost(h1Host, h1IP, o.addr())

	e.mustFetch(executor.Request{URL: "https://" + h1Host + "/p", Method: "PUT", Body: []byte("payload")})

	if got := rec.last(t); got.method != "PUT" || got.body != "payload" || got.path != "/p" {
		t.Fatalf("origin saw %s %s %q", got.method, got.path, got.body)
	}
}
