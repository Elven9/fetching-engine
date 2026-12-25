package httpbackend

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// testPKI is a test CA and a leaf certificate for *.test.example signed by it.
type testPKI struct {
	pool *x509.CertPool
	leaf tls.Certificate
}

var (
	pkiOnce sync.Once
	pki     testPKI
)

func getPKI(t *testing.T) testPKI {
	t.Helper()
	pkiOnce.Do(func() {
		caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		caTmpl := &x509.Certificate{
			SerialNumber:          big.NewInt(1),
			Subject:               pkix.Name{CommonName: "fetch-engine test CA"},
			NotBefore:             time.Now().Add(-time.Hour),
			NotAfter:              time.Now().Add(24 * time.Hour),
			IsCA:                  true,
			KeyUsage:              x509.KeyUsageCertSign,
			BasicConstraintsValid: true,
		}
		caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
		if err != nil {
			panic(err)
		}
		caCert, err := x509.ParseCertificate(caDER)
		if err != nil {
			panic(err)
		}
		leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			panic(err)
		}
		leafTmpl := &x509.Certificate{
			SerialNumber: big.NewInt(2),
			Subject:      pkix.Name{CommonName: "test.example"},
			DNSNames:     []string{"test.example", "*.test.example"},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		leafDER, err := x509.CreateCertificate(rand.Reader, leafTmpl, caCert, &leafKey.PublicKey, caKey)
		if err != nil {
			panic(err)
		}
		pool := x509.NewCertPool()
		pool.AddCert(caCert)
		pki = testPKI{pool: pool, leaf: tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: leafKey}}
	})
	return pki
}

// fakeNet routes public-looking IPs to local listeners. Its resolver maps host names to IPs;
// its Dial maps those IPs (any port) to a local address and passes 127.0.0.1 through (the
// test proxies listen there).
type fakeNet struct {
	mu      sync.Mutex
	hosts   map[string][]netip.Addr
	lookups map[string]int
	// rebind, when set for a host, gives the answer of the n-th lookup (0-based).
	rebind map[string]func(n int) []netip.Addr
	routes map[netip.Addr]string
	names  map[string]string // proxy host name -> local address
	dials  atomic.Int32
}

func newFakeNet() *fakeNet {
	return &fakeNet{
		hosts:   map[string][]netip.Addr{},
		lookups: map[string]int{},
		rebind:  map[string]func(int) []netip.Addr{},
		routes:  map[netip.Addr]string{},
		names:   map[string]string{},
	}
}

// addHost makes host resolve to ip and routes ip to the local address local.
func (n *fakeNet) addHost(host, ip, local string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	a := netip.MustParseAddr(ip)
	n.hosts[host] = []netip.Addr{a}
	n.routes[a] = local
}

// resolveOnly makes host resolve to ips without routing them anywhere.
func (n *fakeNet) resolveOnly(host string, ips ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hosts[host] = nil
	for _, ip := range ips {
		n.hosts[host] = append(n.hosts[host], netip.MustParseAddr(ip))
	}
}

// rebindHost makes the n-th lookup of host (0-based) answer f(n).
func (n *fakeNet) rebindHost(host string, f func(n int) []netip.Addr) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.rebind[host] = f
}

func (n *fakeNet) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	i := n.lookups[host]
	n.lookups[host]++
	if f := n.rebind[host]; f != nil {
		return f(i), nil
	}
	ips, ok := n.hosts[host]
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return ips, nil
}

func (n *fakeNet) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	n.dials.Add(1)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	local, ok := "", false
	if ip, err := netip.ParseAddr(host); err == nil {
		local, ok = n.routes[ip]
		if !ok && ip.IsLoopback() {
			local, ok = addr, true
		}
	} else if l, found := n.names[host]; found {
		local, ok = l, true
	}
	n.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("fakenet: no route to %s:%s", host, port)
	}
	var d net.Dialer
	return d.DialContext(ctx, network, local)
}

// origin is a local test server.
type origin struct {
	srv   *httptest.Server
	conns atomic.Int32 // connections accepted
}

// newTLSOrigin starts a TLS origin with the test leaf. h2 offers only h2, otherwise only
// http/1.1.
func newTLSOrigin(t *testing.T, h2 bool, h http.Handler) *origin {
	t.Helper()
	o := &origin{srv: httptest.NewUnstartedServer(h)}
	o.srv.TLS = &tls.Config{Certificates: []tls.Certificate{getPKI(t).leaf}}
	if h2 {
		o.srv.EnableHTTP2 = true
		o.srv.TLS.NextProtos = []string{"h2", "http/1.1"}
	} else {
		o.srv.TLS.NextProtos = []string{"http/1.1"}
	}
	o.trackConns()
	o.srv.StartTLS()
	t.Cleanup(o.srv.Close)
	return o
}

func newPlainOrigin(t *testing.T, h http.Handler) *origin {
	t.Helper()
	o := &origin{srv: httptest.NewUnstartedServer(h)}
	o.trackConns()
	o.srv.Start()
	t.Cleanup(o.srv.Close)
	return o
}

func (o *origin) trackConns() {
	o.srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			o.conns.Add(1)
		}
	}
}

func (o *origin) addr() string { return o.srv.Listener.Addr().String() }

// env is a backend wired to a fakeNet.
type env struct {
	t   *testing.T
	net *fakeNet
	b   *Backend
}

func newEnv(t *testing.T) *env {
	t.Helper()
	n := newFakeNet()
	b, err := New(Options{RootCAs: getPKI(t).pool, Dial: n.Dial, Resolver: n})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.CloseIdleConnections)
	return &env{t: t, net: n, b: b}
}

// httpOpts returns the built-in HTTP options with a short timeout.
func httpOpts() *executor.HTTPOptions {
	o := profile.BuiltinDefaults().HTTP
	o.Timeout = 5 * time.Second
	return &o
}

func (e *env) fetch(req executor.Request) (executor.Response, error) {
	e.t.Helper()
	if req.HTTP == nil {
		req.HTTP = httpOpts()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return e.b.Fetch(ctx, req)
}

func (e *env) mustFetch(req executor.Request) executor.Response {
	e.t.Helper()
	resp, err := e.fetch(req)
	if err != nil {
		e.t.Fatalf("Fetch(%s): %v", req.URL, err)
	}
	return resp
}

// wantClass asserts err is an *executor.Error of class c.
func wantClass(t *testing.T, err error, c executor.Class) {
	t.Helper()
	xe, ok := err.(*executor.Error)
	if !ok {
		t.Fatalf("error = %#v (%T), want *executor.Error of class %s", err, err, c)
	}
	if xe.Class != c {
		t.Fatalf("error class = %s (%v), want %s", xe.Class, xe, c)
	}
}

// --- test proxies ---

// connectProxy is a minimal HTTP CONNECT proxy, plain or TLS.
type connectProxy struct {
	ln      net.Listener
	mu      sync.Mutex
	targets []string
	auths   []string
}

func newConnectProxy(t *testing.T, n *fakeNet, useTLS bool) *connectProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if useTLS {
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{getPKI(t).leaf}, NextProtos: []string{"http/1.1"}})
	}
	p := &connectProxy{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c, n)
		}
	}()
	return p
}

func (p *connectProxy) serve(c net.Conn, n *fakeNet) {
	defer func() { _ = c.Close() }()
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	p.mu.Lock()
	p.targets = append(p.targets, req.Host)
	p.auths = append(p.auths, req.Header.Get("Proxy-Authorization"))
	p.mu.Unlock()
	if req.Method != http.MethodConnect {
		_, _ = io.WriteString(c, "HTTP/1.1 405 Method Not Allowed\r\nContent-Length: 0\r\n\r\n")
		return
	}
	up, err := n.Dial(context.Background(), "tcp", req.Host)
	if err != nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		return
	}
	defer func() { _ = up.Close() }()
	if _, err := io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	pipe(&bufferedConn{Conn: c, r: br}, up)
}

func (p *connectProxy) seen() (targets, auths []string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...), append([]string(nil), p.auths...)
}

func (p *connectProxy) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// socksProxy is a minimal SOCKS5 proxy (no auth, CONNECT only).
type socksProxy struct {
	ln      net.Listener
	mu      sync.Mutex
	targets []string // "atyp:host:port"
}

func newSocksProxy(t *testing.T, n *fakeNet) *socksProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &socksProxy{ln: ln}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.serve(c, n)
		}
	}()
	return p
}

func (p *socksProxy) serve(c net.Conn, n *fakeNet) {
	defer func() { _ = c.Close() }()
	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 5 {
		return
	}
	if _, err := io.ReadFull(c, make([]byte, hdr[1])); err != nil {
		return
	}
	if _, err := c.Write([]byte{5, 0}); err != nil {
		return
	}
	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil || req[1] != 1 {
		return
	}
	var host, kind string
	switch req[3] {
	case 1:
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host, kind = netip.AddrFrom4([4]byte(b)).String(), "ipv4"
	case 4:
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host, kind = netip.AddrFrom16([16]byte(b)).String(), "ipv6"
	case 3:
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return
		}
		b := make([]byte, l[0])
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host, kind = string(b), "domain"
	default:
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(c, pb); err != nil {
		return
	}
	addr := net.JoinHostPort(host, fmt.Sprint(binary.BigEndian.Uint16(pb)))
	p.mu.Lock()
	p.targets = append(p.targets, kind+":"+addr)
	p.mu.Unlock()
	up, err := n.Dial(context.Background(), "tcp", addr)
	if err != nil {
		_, _ = c.Write([]byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0})
		return
	}
	defer func() { _ = up.Close() }()
	if _, err := c.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	pipe(c, up)
}

func (p *socksProxy) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.targets...)
}

func (p *socksProxy) port() int { return p.ln.Addr().(*net.TCPAddr).Port }

// pipe copies both ways until either side ends.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
}
