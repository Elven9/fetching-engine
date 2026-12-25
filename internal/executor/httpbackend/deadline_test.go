package httpbackend

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
)

// stallHandler blocks until the request is abandoned or the test ends. With partial set it
// first sends headers and half the body.
func stallHandler(t *testing.T, partial bool) http.Handler {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if partial {
			w.Header().Set("Content-Length", "1000")
			_, _ = io.WriteString(w, strings.Repeat("x", 500))
			w.(http.Flusher).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	})
}

// stallEnv starts a stalling origin of the given protocol. The origin is started before the
// env so that its cleanup (which waits for handlers) runs after the release.
func stallEnv(t *testing.T, h2, partial bool) *env {
	t.Helper()
	o := newTLSOrigin(t, h2, stallHandler(t, partial))
	e := newEnv(t)
	e.net.addHost(h2Host, h2IP, o.addr())
	return e
}

func shortTimeout() *executor.HTTPOptions {
	o := httpOpts()
	o.Timeout = 200 * time.Millisecond
	return o
}

func TestHeaderStallIsTargetTimeout(t *testing.T) {
	for _, h2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("h2=%v", h2), func(t *testing.T) {
			e := stallEnv(t, h2, false)
			start := time.Now()

			_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/", HTTP: shortTimeout()})

			wantClass(t, err, executor.ClassTargetTimeout)
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

func TestMidBodyStallIsTargetTimeout(t *testing.T) {
	for _, h2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("h2=%v", h2), func(t *testing.T) {
			e := stallEnv(t, h2, true)
			start := time.Now()

			_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/", HTTP: shortTimeout()})

			wantClass(t, err, executor.ClassTargetTimeout)
			if d := time.Since(start); d > 3*time.Second {
				t.Fatalf("took %v", d)
			}
		})
	}
}

func TestDialTimeoutIsTargetTimeout(t *testing.T) {
	n := newFakeNet()
	n.resolveOnly(h2Host, h2IP)
	b, err := New(Options{
		RootCAs:  getPKI(t).pool,
		Resolver: n,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	b.dialTimeout = 100 * time.Millisecond

	_, err = b.Fetch(t.Context(), executor.Request{URL: "https://" + h2Host + "/", HTTP: httpOpts()})

	wantClass(t, err, executor.ClassTargetTimeout)
}

func TestTLSHandshakeTimeoutIsTargetTimeout(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(io.Discard, c); _ = c.Close() }() // never answer
		}
	}()
	e := newEnv(t)
	e.b.handshakeTimeout = 100 * time.Millisecond
	e.net.addHost(h2Host, h2IP, ln.Addr().String())

	_, err = e.fetch(executor.Request{URL: "https://" + h2Host + "/"})

	wantClass(t, err, executor.ClassTargetTimeout)
}

func TestCallerCancelIsCanceled(t *testing.T) {
	e := stallEnv(t, true, false)
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)

	_, err := e.b.Fetch(ctx, executor.Request{URL: "https://" + h2Host + "/", HTTP: httpOpts()})

	wantClass(t, err, executor.ClassCanceled)
}

func TestCallerDeadlineIsTargetTimeout(t *testing.T) {
	e := stallEnv(t, false, false)
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()

	_, err := e.b.Fetch(ctx, executor.Request{URL: "https://" + h2Host + "/", HTTP: httpOpts()})

	wantClass(t, err, executor.ClassTargetTimeout)
}
