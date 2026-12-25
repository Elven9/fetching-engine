package httpbackend

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// recorder remembers facts about the requests a test origin served.
type recorder struct {
	mu   sync.Mutex
	reqs []recorded
}

type recorded struct {
	proto, method, path, body string
	header                    http.Header
}

func (r *recorder) record(req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, recorded{proto: req.Proto, method: req.Method, path: req.URL.Path, body: string(body), header: req.Header.Clone()})
}

func (r *recorder) all() []recorded {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reqs)
}

func (r *recorder) last(t *testing.T) recorded {
	t.Helper()
	all := r.all()
	if len(all) == 0 {
		t.Fatal("origin saw no request")
	}
	return all[len(all)-1]
}

// okHandler records the request and answers 200 "hello".
func okHandler(rec *recorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "hello")
	})
}

const (
	h2Host    = "h2.test.example"
	h1Host    = "h1.test.example"
	plainHost = "plain.test.example"
	h2IP      = "203.0.113.10"
	h1IP      = "203.0.113.11"
	plainIP   = "203.0.113.12"
)

func TestH2IsNegotiatedWhenOriginOffersIt(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, okHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())

	resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/x", Method: "GET"})

	if got := rec.last(t).proto; got != "HTTP/2.0" {
		t.Fatalf("origin saw %s, want HTTP/2.0", got)
	}
	if resp.Target != (executor.TargetStatus{Class: executor.TargetOK, Code: 200}) || string(resp.Body) != "hello" {
		t.Fatalf("resp = %+v", resp)
	}
}

func TestHTTP1IsUsedWhenOriginOffersOnlyHTTP1(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, false, okHandler(rec))
	e.net.addHost(h1Host, h1IP, o.addr())

	resp := e.mustFetch(executor.Request{URL: "https://" + h1Host + "/x"})

	if got := rec.last(t).proto; got != "HTTP/1.1" {
		t.Fatalf("origin saw %s, want HTTP/1.1", got)
	}
	if string(resp.Body) != "hello" {
		t.Fatalf("body = %q", resp.Body)
	}
}

func TestPlainHTTPTargetUsesPlainTCP(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newPlainOrigin(t, okHandler(rec))
	e.net.addHost(plainHost, plainIP, o.addr())

	resp := e.mustFetch(executor.Request{URL: "http://" + plainHost + "/x"})

	if got := rec.last(t).proto; got != "HTTP/1.1" {
		t.Fatalf("origin saw %s, want HTTP/1.1", got)
	}
	if string(resp.Body) != "hello" {
		t.Fatalf("body = %q", resp.Body)
	}
}

func TestConnectionsArePooledPerHost(t *testing.T) {
	for _, h2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("h2=%v", h2), func(t *testing.T) {
			e := newEnv(t)
			o := newTLSOrigin(t, h2, okHandler(&recorder{}))
			e.net.addHost(h2Host, h2IP, o.addr())
			for range 3 {
				e.mustFetch(executor.Request{URL: "https://" + h2Host + "/x"})
			}
			if got := o.conns.Load(); got != 1 {
				t.Fatalf("origin accepted %d connections, want 1", got)
			}
		})
	}
}

func TestPooledConnectionClosedByOriginIsReplacedForGet(t *testing.T) {
	for _, h2 := range []bool{true, false} {
		t.Run(fmt.Sprintf("h2=%v", h2), func(t *testing.T) {
			e := newEnv(t)
			o := newTLSOrigin(t, h2, okHandler(&recorder{}))
			e.net.addHost(h2Host, h2IP, o.addr())
			e.mustFetch(executor.Request{URL: "https://" + h2Host + "/x"})
			o.srv.CloseClientConnections()

			resp := e.mustFetch(executor.Request{URL: "https://" + h2Host + "/x"})

			if string(resp.Body) != "hello" || o.conns.Load() != 2 {
				t.Fatalf("body %q over %d connections", resp.Body, o.conns.Load())
			}
		})
	}
}

func TestConcurrentFetchesSucceed(t *testing.T) {
	e := newEnv(t)
	o2 := newTLSOrigin(t, true, okHandler(&recorder{}))
	o1 := newTLSOrigin(t, false, okHandler(&recorder{}))
	e.net.addHost(h2Host, h2IP, o2.addr())
	e.net.addHost(h1Host, h1IP, o1.addr())
	var wg sync.WaitGroup
	errs := make(chan error, 20)
	for i := range 20 {
		host := h2Host
		if i%2 == 1 {
			host = h1Host
		}
		wg.Go(func() {
			resp, err := e.fetch(executor.Request{URL: "https://" + host + "/x"})
			if err == nil && string(resp.Body) != "hello" {
				err = fmt.Errorf("body %q", resp.Body)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestFetchThroughHTTPConnectProxyTunnelsToCheckedIP(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, okHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())
	p := newConnectProxy(t, e.net, false)

	e.mustFetch(executor.Request{
		URL:      "https://" + h2Host + "/x",
		Identity: executor.ResolvedIdentity{ProxyURL: fmt.Sprintf("http://user:pa%%3Ass@127.0.0.1:%d", p.port())},
	})

	targets, auths := p.seen()
	if !slices.Equal(targets, []string{h2IP + ":443"}) {
		t.Fatalf("CONNECT targets = %v, want [%s:443]", targets, h2IP)
	}
	if want := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:pa:ss")); auths[0] != want {
		t.Fatalf("Proxy-Authorization = %q, want %q", auths[0], want)
	}
	if got := rec.last(t).proto; got != "HTTP/2.0" {
		t.Fatalf("origin saw %s through the tunnel, want HTTP/2.0", got)
	}
}

func TestFetchThroughHTTPSProxyUsesTLSToTheProxy(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, okHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())
	p := newConnectProxy(t, e.net, true)
	e.net.names["proxy.test.example"] = p.ln.Addr().String()

	e.mustFetch(executor.Request{
		URL:      "https://" + h2Host + "/x",
		Identity: executor.ResolvedIdentity{ProxyURL: fmt.Sprintf("https://proxy.test.example:%d", p.port())},
	})

	if targets, _ := p.seen(); !slices.Equal(targets, []string{h2IP + ":443"}) {
		t.Fatalf("CONNECT targets = %v", targets)
	}
	if got := rec.last(t).proto; got != "HTTP/2.0" {
		t.Fatalf("origin saw %s, want HTTP/2.0", got)
	}
}

func TestFetchThroughSOCKS5ProxySendsCheckedIP(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, okHandler(rec))
	e.net.addHost(h2Host, h2IP, o.addr())
	p := newSocksProxy(t, e.net)

	e.mustFetch(executor.Request{
		URL:      "https://" + h2Host + "/x",
		Identity: executor.ResolvedIdentity{ProxyURL: fmt.Sprintf("socks5://127.0.0.1:%d", p.port())},
	})

	if got := p.seen(); !slices.Equal(got, []string{"ipv4:" + h2IP + ":443"}) {
		t.Fatalf("SOCKS5 targets = %v", got)
	}
	if got := rec.last(t).proto; got != "HTTP/2.0" {
		t.Fatalf("origin saw %s, want HTTP/2.0", got)
	}
}

func TestPlainHTTPTargetThroughHTTPProxyUsesConnect(t *testing.T) {
	e := newEnv(t)
	o := newPlainOrigin(t, okHandler(&recorder{}))
	e.net.addHost(plainHost, plainIP, o.addr())
	p := newConnectProxy(t, e.net, false)

	resp := e.mustFetch(executor.Request{
		URL:      "http://" + plainHost + "/x",
		Identity: executor.ResolvedIdentity{ProxyURL: fmt.Sprintf("http://127.0.0.1:%d", p.port())},
	})

	if targets, _ := p.seen(); !slices.Equal(targets, []string{plainIP + ":80"}) {
		t.Fatalf("CONNECT targets = %v", targets)
	}
	if string(resp.Body) != "hello" {
		t.Fatalf("body = %q", resp.Body)
	}
}

func TestProxyRefusingConnectIsTargetUnreachable(t *testing.T) {
	e := newEnv(t)
	e.net.resolveOnly("noroute.test.example", "203.0.113.99") // the proxy has no route to it
	p := newConnectProxy(t, e.net, false)

	_, err := e.fetch(executor.Request{
		URL:      "https://noroute.test.example/",
		Identity: executor.ResolvedIdentity{ProxyURL: fmt.Sprintf("http://127.0.0.1:%d", p.port())},
	})

	wantClass(t, err, executor.ClassTargetUnreachable)
}

func TestUntrustedCertificateIsTargetUnreachable(t *testing.T) {
	n := newFakeNet()
	b, err := New(Options{RootCAs: x509.NewCertPool(), Dial: n.Dial, Resolver: n})
	if err != nil {
		t.Fatal(err)
	}
	o := newTLSOrigin(t, true, okHandler(&recorder{}))
	n.addHost(h2Host, h2IP, o.addr())

	_, err = b.Fetch(t.Context(), executor.Request{URL: "https://" + h2Host + "/", HTTP: httpOpts()})

	wantClass(t, err, executor.ClassTargetUnreachable)
}

func TestCertificateNotMatchingURLHostIsTargetUnreachable(t *testing.T) {
	e := newEnv(t)
	o := newTLSOrigin(t, true, okHandler(&recorder{}))
	e.net.addHost("other.example", h2IP, o.addr())

	_, err := e.fetch(executor.Request{URL: "https://other.example/"})

	wantClass(t, err, executor.ClassTargetUnreachable)
}

// helloOrigin starts an h2 origin that captures the ClientHello it receives.
func helloOrigin(t *testing.T) (*origin, func() *tls.ClientHelloInfo) {
	t.Helper()
	var mu sync.Mutex
	var hello *tls.ClientHelloInfo
	o := newTLSOrigin(t, true, okHandler(&recorder{}))
	o.srv.TLS.GetConfigForClient = func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		mu.Lock()
		hello = chi
		mu.Unlock()
		return nil, nil
	}
	return o, func() *tls.ClientHelloInfo {
		mu.Lock()
		defer mu.Unlock()
		return hello
	}
}

func TestChromeHelloLooksLikeChrome(t *testing.T) {
	e := newEnv(t)
	o, hello := helloOrigin(t)
	e.net.addHost(h2Host, h2IP, o.addr())

	e.mustFetch(executor.Request{URL: "https://" + h2Host + "/"})

	chi := hello()
	if !slices.Equal(chi.SupportedProtos, []string{"h2", "http/1.1"}) {
		t.Fatalf("ALPN = %v, want [h2 http/1.1]", chi.SupportedProtos)
	}
	// crypto/tls never sends GREASE or compress_certificate (27); Chrome does.
	if !slices.ContainsFunc(chi.Extensions, isGREASE) || !slices.Contains(chi.Extensions, 27) {
		t.Fatalf("extensions %v lack Chrome's GREASE / compress_certificate", chi.Extensions)
	}
	if chi.ServerName != h2Host {
		t.Fatalf("SNI = %q, want %q", chi.ServerName, h2Host)
	}
}

func TestFirefoxHelloLooksLikeFirefox(t *testing.T) {
	n := newFakeNet()
	b, err := New(Options{Hello: profile.HelloFirefox, RootCAs: getPKI(t).pool, Dial: n.Dial, Resolver: n})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.CloseIdleConnections)
	o, hello := helloOrigin(t)
	n.addHost(h2Host, h2IP, o.addr())

	if _, err := b.Fetch(t.Context(), executor.Request{URL: "https://" + h2Host + "/", HTTP: httpOpts()}); err != nil {
		t.Fatal(err)
	}

	chi := hello()
	// Firefox sends record_size_limit (28) and no GREASE; crypto/tls sends neither.
	if !slices.Contains(chi.Extensions, 28) || slices.ContainsFunc(chi.Extensions, isGREASE) {
		t.Fatalf("extensions %v do not look like Firefox", chi.Extensions)
	}
}

func isGREASE(ext uint16) bool { return ext&0x0f0f == 0x0a0a && ext>>8 == ext&0xff }

func TestUnknownHelloIsRejected(t *testing.T) {
	if _, err := New(Options{Hello: "safari"}); err == nil {
		t.Fatal("New accepted an unknown hello")
	}
}

func TestKindIsHTTP(t *testing.T) {
	b, err := New(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if b.Kind() != executor.BackendHTTP {
		t.Fatalf("Kind = %s", b.Kind())
	}
}

func TestConnectionRefusedIsTargetUnreachable(t *testing.T) {
	e := newEnv(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	e.net.addHost(h2Host, h2IP, addr)

	_, err = e.fetch(executor.Request{URL: "https://" + h2Host + "/"})

	wantClass(t, err, executor.ClassTargetUnreachable)
}

func TestDNSFailureIsTargetUnreachable(t *testing.T) {
	e := newEnv(t)

	_, err := e.fetch(executor.Request{URL: "https://missing.test.example/"})

	wantClass(t, err, executor.ClassTargetUnreachable)
}
