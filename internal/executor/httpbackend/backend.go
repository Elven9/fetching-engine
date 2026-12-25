// Package httpbackend is the executor's HTTP backend (executor.md, Backend: HTTP).
//
// Every TLS connection it makes, to a target or to an https proxy, uses uTLS with a browser
// ClientHello. The negotiated ALPN protocol picks the transport: golang.org/x/net/http2 for h2,
// a minimal HTTP/1.1 client otherwise. Connections are pooled per (scheme, host, port, proxy).
//
// The backend resolves every host itself and refuses with target_forbidden if any resolved IP
// is forbidden by the Private Network Policy (package netpolicy). It does so on every request
// and every redirect hop, and then connects to a checked IP, directly or through the
// identity's proxy, so DNS rebinding can't get around the check.
//
// The backend never transcodes: it returns the raw body and the Content-Type header, and the
// executor shell transcodes.
//
// An opt-in network test (FETCH_ENGINE_NETTEST=1) fetches a public TLS echo service and checks
// that the JA4 fingerprint matches the configured browser ClientHello; see nettest_test.go.
package httpbackend

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/http2"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

const (
	defaultDialTimeout      = 10 * time.Second
	defaultHandshakeTimeout = 10 * time.Second
	// maxIdlePerKey caps idle HTTP/1.1 connections kept per pool key.
	maxIdlePerKey = 4
	// idleTimeout closes pooled connections that stayed unused this long.
	idleTimeout = 90 * time.Second
	// redirectDrainLimit is how much of a followed redirect's body is read so the connection
	// can be reused. A longer body closes the connection instead.
	redirectDrainLimit = 64 << 10
	// maxHeaderBytes bounds an HTTP/1.1 response header block.
	maxHeaderBytes = 1 << 20
)

// Resolver resolves host names to IP addresses. *net.Resolver implements it.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Options configure a Backend. The zero value is valid: Chrome ClientHello, system roots,
// net.Dialer and net.DefaultResolver.
type Options struct {
	// Hello is engine.tls.hello: profile.HelloChrome (default when empty) or
	// profile.HelloFirefox.
	Hello string
	// RootCAs verify target and https-proxy certificates. nil means the system roots.
	RootCAs *x509.CertPool
	// Dial makes raw TCP connections, to a checked target IP or to a proxy. nil means a
	// net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
	// Resolver resolves target hosts for the private network check. nil means
	// net.DefaultResolver. Proxy hosts are not resolved through it: Dial gets them as given.
	Resolver Resolver
}

// Backend is the HTTP backend. It is safe for concurrent use.
type Backend struct {
	hello    utls.ClientHelloID
	roots    *x509.CertPool
	dial     func(ctx context.Context, network, addr string) (net.Conn, error)
	resolver Resolver
	h2       *http2.Transport

	// Overridable by tests.
	dialTimeout      time.Duration
	handshakeTimeout time.Duration
	now              func() time.Time

	mu   sync.Mutex
	idle map[poolKey][]*h1Conn
	h2cc map[poolKey][]*http2.ClientConn
}

var _ executor.Backend = (*Backend)(nil)

// New returns a Backend. It fails only on an unknown Hello.
func New(opts Options) (*Backend, error) {
	var hello utls.ClientHelloID
	switch opts.Hello {
	case "", profile.HelloChrome:
		hello = utls.HelloChrome_Auto
	case profile.HelloFirefox:
		hello = utls.HelloFirefox_Auto
	default:
		return nil, fmt.Errorf("httpbackend: unknown tls hello %q (want %q or %q)",
			opts.Hello, profile.HelloChrome, profile.HelloFirefox)
	}
	b := &Backend{
		hello:            hello,
		roots:            opts.RootCAs,
		dial:             opts.Dial,
		resolver:         opts.Resolver,
		dialTimeout:      defaultDialTimeout,
		handshakeTimeout: defaultHandshakeTimeout,
		now:              time.Now,
		idle:             map[poolKey][]*h1Conn{},
		h2cc:             map[poolKey][]*http2.ClientConn{},
		h2: &http2.Transport{
			// The body is returned as the target sent it; nothing is requested or decoded
			// behind the caller's back.
			DisableCompression: true,
			IdleConnTimeout:    idleTimeout,
			ReadIdleTimeout:    30 * time.Second,
		},
	}
	if b.dial == nil {
		d := &net.Dialer{}
		b.dial = d.DialContext
	}
	if b.resolver == nil {
		b.resolver = net.DefaultResolver
	}
	return b, nil
}

// Kind returns executor.BackendHTTP.
func (b *Backend) Kind() executor.BackendKind { return executor.BackendHTTP }

// CloseIdleConnections closes pooled connections that are not carrying a request.
func (b *Backend) CloseIdleConnections() {
	b.mu.Lock()
	idle := b.idle
	b.idle = map[poolKey][]*h1Conn{}
	var keep = map[poolKey][]*http2.ClientConn{}
	var closeH2 []*http2.ClientConn
	for k, ccs := range b.h2cc {
		for _, cc := range ccs {
			if cc.State().StreamsActive == 0 {
				closeH2 = append(closeH2, cc)
			} else {
				keep[k] = append(keep[k], cc)
			}
		}
	}
	b.h2cc = keep
	b.mu.Unlock()
	for _, pcs := range idle {
		for _, pc := range pcs {
			_ = pc.conn.Close()
		}
	}
	for _, cc := range closeH2 {
		_ = cc.Close()
	}
}

// Fetch runs one request, following redirects, and reads the final body into memory. The
// error is always an *executor.Error.
func (b *Backend) Fetch(ctx context.Context, req executor.Request) (executor.Response, error) {
	resp, err := b.fetch(ctx, req)
	if err != nil {
		return executor.Response{}, err
	}
	return resp, nil
}

func (b *Backend) fetch(ctx context.Context, req executor.Request) (executor.Response, *executor.Error) {
	opts := profile.BuiltinDefaults().HTTP
	if req.HTTP != nil {
		opts = *req.HTTP
	}
	method := strings.ToUpper(req.Method)
	if method == "" {
		method = http.MethodGet
	}
	u, err := url.Parse(req.URL)
	if err != nil {
		return executor.Response{}, executor.NewError(executor.ClassTargetUnreachable, "invalid URL")
	}
	if e := checkTargetURL(u); e != nil {
		return executor.Response{}, e
	}
	px, e := parseProxy(req.Identity.ProxyURL)
	if e != nil {
		return executor.Response{}, e
	}

	body := req.Body
	dropBody := false
	for hop := 0; ; hop++ {
		follow := hop < opts.FollowRedirects
		h := buildHeader(req, opts, dropBody)
		res, e := b.do(ctx, method, u, h, body, px, opts, follow)
		if e != nil {
			return executor.Response{}, e
		}
		loc := res.header.Get("Location")
		if !follow || !isRedirect(res.status) || loc == "" {
			return executor.Response{
				Target:      executor.TargetFromCode(res.status),
				FinalURL:    u.String(),
				ContentType: res.header.Get("Content-Type"),
				Body:        res.body,
				RetryAfter:  parseRetryAfter(res.header.Get("Retry-After"), b.now()),
			}, nil
		}
		next, err := u.Parse(loc)
		if err != nil {
			return executor.Response{}, executor.NewError(executor.ClassTargetUnreachable,
				fmt.Sprintf("redirect %d: invalid Location", res.status))
		}
		if e := checkTargetURL(next); e != nil {
			return executor.Response{}, executor.NewError(executor.ClassTargetUnreachable,
				fmt.Sprintf("redirect %d: %s", res.status, e.Message))
		}
		switch res.status {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther:
			// As net/http does: anything but GET/HEAD becomes a GET without the body.
			if method != http.MethodGet && method != http.MethodHead {
				method = http.MethodGet
			}
			body = nil
			dropBody = true
		}
		// 307/308 keep the method and the body.
		u = next
	}
}

func isRedirect(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func checkTargetURL(u *url.URL) *executor.Error {
	if u.Scheme != "http" && u.Scheme != "https" {
		return executor.NewError(executor.ClassTargetUnreachable,
			fmt.Sprintf("unsupported URL scheme %q", u.Scheme))
	}
	if u.Hostname() == "" {
		return executor.NewError(executor.ClassTargetUnreachable, "URL has no host")
	}
	return nil
}

// parseProxy parses an identity's proxy_url. The URL may carry secrets, so errors never
// include it.
func parseProxy(raw string) (*url.URL, *executor.Error) {
	if raw == "" {
		return nil, nil
	}
	px, err := url.Parse(raw)
	if err != nil || px.Hostname() == "" {
		return nil, executor.NewError(executor.ClassTargetUnreachable, "invalid proxy URL")
	}
	switch px.Scheme {
	case "http", "https", "socks5":
		return px, nil
	}
	return nil, executor.NewError(executor.ClassTargetUnreachable,
		fmt.Sprintf("unsupported proxy scheme %q", px.Scheme))
}

// buildHeader builds one hop's request header: the caller's header, then the identity's
// headers (the identity wins on a conflict), the identity's cookies, the User-Agent and
// Accept-Language.
func buildHeader(req executor.Request, opts profile.HTTPOptions, dropBody bool) http.Header {
	h := http.Header{}
	for k, vs := range req.Header {
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	if dropBody {
		for _, k := range []string{"Content-Type", "Content-Length", "Content-Encoding", "Transfer-Encoding"} {
			h.Del(k)
		}
	}
	for k, vs := range req.Identity.Headers {
		h.Del(k)
		for _, v := range vs {
			h.Add(k, v)
		}
	}
	if len(req.Identity.Cookies) > 0 {
		parts := make([]string, 0, len(req.Identity.Cookies))
		for _, c := range req.Identity.Cookies {
			parts = append(parts, c.Name+"="+c.Value)
		}
		h.Set("Cookie", strings.Join(parts, "; "))
	}
	switch {
	case req.Identity.UserAgent != "":
		h.Set("User-Agent", req.Identity.UserAgent)
	case h.Get("User-Agent") == "" && opts.UserAgent != "":
		h.Set("User-Agent", opts.UserAgent)
	}
	if req.Identity.Locale != "" && h.Get("Accept-Language") == "" {
		h.Set("Accept-Language", req.Identity.Locale)
	}
	h.Del("Host")
	return h
}

// hopResult is one hop's response with its body read.
type hopResult struct {
	status int
	header http.Header
	body   []byte
}

var (
	errHeaderTimeout = errors.New("no response headers before the deadline")
	errBodyTimeout   = errors.New("body not read before the deadline")
)

// do sends one request (one redirect hop) and reads its body. With follow set, the body of a
// redirect with a Location is drained and dropped.
func (b *Backend) do(ctx context.Context, method string, u *url.URL, h http.Header, body []byte,
	px *url.URL, opts profile.HTTPOptions, follow bool) (*hopResult, *executor.Error) {
	host := u.Hostname()
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	key := poolKey{scheme: u.Scheme, host: host, port: port}
	if px != nil {
		key.proxy = px.String()
	}

	rctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	ips, err := b.resolve(rctx, host)
	if err != nil {
		return nil, classify(ctx, rctx, err)
	}

	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	hreq, err := http.NewRequestWithContext(rctx, method, u.String(), rd)
	if err != nil {
		return nil, executor.NewError(executor.ClassTargetUnreachable, err.Error())
	}
	hreq.Header = h

	// One timer, re-armed per phase: response headers, then the whole body. Both use the
	// profile's http.timeout. When it fires it cancels rctx with a timeout cause, which aborts
	// an h2 stream and, for HTTP/1.1, sets the connection's read deadline to the past.
	timer := time.AfterFunc(time.Hour, func() {})
	timer.Stop()
	defer func() { timer.Stop() }()
	arm := func(cause error) {
		timer.Stop()
		if opts.Timeout > 0 {
			timer = time.AfterFunc(opts.Timeout, func() { cancel(cause) })
		}
	}

	resp, err := b.roundTrip(rctx, hreq, key, ips, px, func() { arm(errHeaderTimeout) })
	if err != nil {
		return nil, classify(ctx, rctx, err)
	}
	arm(errBodyTimeout)
	defer func() { _ = resp.Body.Close() }()

	res := &hopResult{status: resp.StatusCode, header: resp.Header}
	if follow && isRedirect(resp.StatusCode) && resp.Header.Get("Location") != "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, redirectDrainLimit))
		return res, nil
	}
	if opts.MaxBody > 0 && resp.ContentLength > opts.MaxBody {
		return nil, tooLarge(opts.MaxBody)
	}
	var data []byte
	if opts.MaxBody > 0 {
		data, err = io.ReadAll(io.LimitReader(resp.Body, opts.MaxBody+1))
	} else {
		data, err = io.ReadAll(resp.Body)
	}
	if err != nil {
		return nil, classify(ctx, rctx, err)
	}
	if opts.MaxBody > 0 && int64(len(data)) > opts.MaxBody {
		return nil, tooLarge(opts.MaxBody)
	}
	res.body = data
	return res, nil
}

func tooLarge(max int64) *executor.Error {
	return executor.NewError(executor.ClassBodyTooLarge,
		fmt.Sprintf("response body exceeds max_body (%d bytes)", max))
}

// classify maps an error to its executor class. ctx is the caller's context, rctx the hop's
// context carrying the timeout cause.
func classify(ctx, rctx context.Context, err error) *executor.Error {
	var xe *executor.Error
	if errors.As(err, &xe) {
		return xe
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			return executor.NewError(executor.ClassTargetTimeout, "context deadline exceeded")
		}
		return executor.NewError(executor.ClassCanceled, "context canceled")
	}
	if cause := context.Cause(rctx); errors.Is(cause, errHeaderTimeout) || errors.Is(cause, errBodyTimeout) {
		return executor.NewError(executor.ClassTargetTimeout, cause.Error())
	}
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return executor.NewError(executor.ClassTargetTimeout, err.Error())
	}
	return executor.NewError(executor.ClassTargetUnreachable, err.Error())
}
