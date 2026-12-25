package httpbackend

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// chainHandler serves /r/<n>: a 302 to /r/<n-1>, and 200 at /r/0.
func chainHandler(rec *recorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/r/"))
		if n > 0 {
			http.Redirect(w, r, fmt.Sprintf("/r/%d", n-1), http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("done"))
	})
}

func chainEnv(t *testing.T) (*env, *recorder) {
	t.Helper()
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, chainHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())
	return e, rec
}

func redirectOpts(n int) *executor.HTTPOptions {
	o := httpOpts()
	o.FollowRedirects = n
	return o
}

func TestRedirectsAreFollowedAndFinalURLIsTheLastURL(t *testing.T) {
	e, _ := chainEnv(t)

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/r/3", HTTP: redirectOpts(5)})

	if resp.Target.Code != 200 || string(resp.Body) != "done" {
		t.Fatalf("resp = %+v", resp)
	}
	if want := "https://" + h2Host + "/r/0"; resp.FinalURL != want {
		t.Fatalf("FinalURL = %q, want %q", resp.FinalURL, want)
	}
}

func TestRedirectsBeyondTheLimitReturnTheLast3xx(t *testing.T) {
	e, rec := chainEnv(t)

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/r/9", HTTP: redirectOpts(2)})

	if resp.Target != (executor.TargetStatus{Class: executor.TargetOK, Code: 302}) {
		t.Fatalf("Target = %+v, want ok 302", resp.Target)
	}
	if want := "https://" + h2Host + "/r/7"; resp.FinalURL != want {
		t.Fatalf("FinalURL = %q, want %q", resp.FinalURL, want)
	}
	if got := len(rec.all()); got != 3 {
		t.Fatalf("origin served %d requests, want 3", got)
	}
}

func TestZeroFollowRedirectsReturnsTheFirst3xx(t *testing.T) {
	e, rec := chainEnv(t)

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/r/1", HTTP: redirectOpts(0)})

	if resp.Target.Code != 302 || len(rec.all()) != 1 {
		t.Fatalf("Target = %+v after %d requests", resp.Target, len(rec.all()))
	}
}

// redirectingOrigin answers /start with the given code to /echo, and records /echo.
func redirectingOrigin(t *testing.T, code int) (*env, *recorder) {
	t.Helper()
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/echo", code)
			return
		}
		rec.record(r)
	}))
	e.net.addHost(h2Host, h2IP, o.addr())
	return e, rec
}

func TestPostRedirectedBy301To303BecomesGetWithoutBody(t *testing.T) {
	for _, code := range []int{301, 302, 303} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			e, rec := redirectingOrigin(t, code)

			e.mustFetch(executor.Request{
				URL: "https://" + h2Host + "/start", Method: "POST", Body: []byte(`{"a":1}`),
				Header: http.Header{"Content-Type": {"application/json"}},
			})

			got := rec.last(t)
			if got.method != "GET" || got.body != "" || got.header.Get("Content-Type") != "" {
				t.Fatalf("redirected request = %s body %q content-type %q", got.method, got.body, got.header.Get("Content-Type"))
			}
		})
	}
}

func TestPostRedirectedBy307Or308KeepsMethodAndBody(t *testing.T) {
	for _, code := range []int{307, 308} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			e, rec := redirectingOrigin(t, code)

			e.mustFetch(executor.Request{URL: "https://" + h2Host + "/start", Method: "POST", Body: []byte(`{"a":1}`)})

			got := rec.last(t)
			if got.method != "POST" || got.body != `{"a":1}` {
				t.Fatalf("redirected request = %s body %q", got.method, got.body)
			}
		})
	}
}

func TestIdentityCookiesAreSentOnEveryHopAndSetCookieIsIgnored(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	h1 := newTLSOrigin(t, false, okHandler(rec))
	h2 := newTLSOrigin(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		http.SetCookie(w, &http.Cookie{Name: "fromtarget", Value: "1"})
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/b", http.StatusFound)
			return
		}
		http.Redirect(w, r, "https://"+h1Host+"/c", http.StatusFound)
	}))
	e.net.addHost(h2Host, h2IP, h2.addr())
	e.net.addHost(h1Host, h1IP, h1.addr())

	resp := e.mustFetch(executor.Request{
		URL:      "https://" + h2Host + "/a",
		Identity: executor.ResolvedIdentity{Cookies: []*http.Cookie{{Name: "sid", Value: "abc=="}}},
	})

	if resp.FinalURL != "https://"+h1Host+"/c" {
		t.Fatalf("FinalURL = %q", resp.FinalURL)
	}
	var cookies []string
	for _, r := range rec.all() {
		cookies = append(cookies, r.path+" "+r.header.Get("Cookie"))
	}
	if want := []string{"/a sid=abc==", "/b sid=abc==", "/c sid=abc=="}; !slices.Equal(cookies, want) {
		t.Fatalf("cookies per hop = %q, want %q", cookies, want)
	}
}
