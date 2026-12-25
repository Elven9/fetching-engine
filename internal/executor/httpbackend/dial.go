package httpbackend

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	utls "github.com/refraction-networking/utls"
	"golang.org/x/net/proxy"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/netpolicy"
)

// resolve returns the IPs of host, refusing with target_forbidden if any of them is forbidden.
// A literal IP is checked as is.
func (b *Backend) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		lctx, cancel := context.WithTimeout(ctx, b.dialTimeout)
		defer cancel()
		ips, err = b.resolver.LookupNetIP(lctx, "ip", host)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", host, err)
		}
		if len(ips) == 0 {
			return nil, fmt.Errorf("resolve %s: no addresses", host)
		}
	}
	for _, ip := range ips {
		if netpolicy.ForbiddenAddr(ip) {
			return nil, executor.NewError(executor.ClassTargetForbidden,
				fmt.Sprintf("%s resolves to a forbidden address", host))
		}
	}
	return ips, nil
}

// connect opens a new connection to one of the checked ips, through the proxy if any, and
// runs the uTLS handshake for https. It returns the connection and the negotiated protocol
// ("h2" or "http/1.1").
func (b *Backend) connect(ctx context.Context, key poolKey, ips []netip.Addr, px *url.URL) (net.Conn, string, error) {
	dctx, cancel := context.WithTimeout(ctx, b.dialTimeout)
	defer cancel()
	var raw net.Conn
	var err error
	for _, ip := range ips {
		addr := net.JoinHostPort(ip.Unmap().String(), key.port)
		raw, err = b.dialVia(dctx, px, addr)
		if err == nil || dctx.Err() != nil {
			break
		}
	}
	if err != nil {
		return nil, "", err
	}
	if key.scheme == "http" {
		return raw, "http/1.1", nil
	}
	hctx, hcancel := context.WithTimeout(ctx, b.handshakeTimeout)
	defer hcancel()
	uc, err := b.handshake(hctx, raw, key.host, false)
	if err != nil {
		return nil, "", err
	}
	proto := uc.ConnectionState().NegotiatedProtocol
	if proto != "h2" {
		proto = "http/1.1"
	}
	return uc, proto, nil
}

// handshake runs a uTLS client handshake on raw with SNI and verification name serverName.
// h1Only restricts ALPN to http/1.1 (used for the hop to an https proxy, which must speak
// HTTP/1.1 CONNECT).
func (b *Backend) handshake(ctx context.Context, raw net.Conn, serverName string, h1Only bool) (*utls.UConn, error) {
	cfg := &utls.Config{
		ServerName: serverName,
		RootCAs:    b.roots,
		NextProtos: []string{"h2", "http/1.1"},
	}
	var uc *utls.UConn
	if h1Only {
		spec, err := utls.UTLSIdToSpec(b.hello)
		if err != nil {
			_ = raw.Close()
			return nil, fmt.Errorf("tls hello: %w", err)
		}
		for _, ext := range spec.Extensions {
			if alpn, ok := ext.(*utls.ALPNExtension); ok {
				alpn.AlpnProtocols = []string{"http/1.1"}
			}
		}
		cfg.NextProtos = []string{"http/1.1"}
		uc = utls.UClient(raw, cfg, utls.HelloCustom)
		if err := uc.ApplyPreset(&spec); err != nil {
			_ = raw.Close()
			return nil, fmt.Errorf("tls hello: %w", err)
		}
	} else {
		uc = utls.UClient(raw, cfg, b.hello)
	}
	if err := uc.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("tls handshake with %s: %w", serverName, err)
	}
	return uc, nil
}

// dialVia opens a raw TCP stream to addr (a checked IP and port), directly or through the
// proxy. The proxy is dialed by the backend itself, never through net/http.
func (b *Backend) dialVia(ctx context.Context, px *url.URL, addr string) (net.Conn, error) {
	if px == nil {
		return b.dial(ctx, "tcp", addr)
	}
	proxyAddr := px.Host
	if px.Port() == "" {
		proxyAddr = net.JoinHostPort(px.Hostname(), map[string]string{"http": "80", "https": "443", "socks5": "1080"}[px.Scheme])
	}
	switch px.Scheme {
	case "socks5":
		var auth *proxy.Auth
		if px.User != nil {
			pass, _ := px.User.Password()
			auth = &proxy.Auth{User: px.User.Username(), Password: pass}
		}
		d, err := proxy.SOCKS5("tcp", proxyAddr, auth, dialFunc(b.dial))
		if err != nil {
			return nil, fmt.Errorf("socks5 proxy: %w", err)
		}
		c, err := d.(proxy.ContextDialer).DialContext(ctx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("socks5 proxy: %w", err)
		}
		return c, nil
	default: // http, https
		c, err := b.dial(ctx, "tcp", proxyAddr)
		if err != nil {
			return nil, fmt.Errorf("dial proxy: %w", err)
		}
		if px.Scheme == "https" {
			uc, err := b.handshake(ctx, c, px.Hostname(), true)
			if err != nil {
				return nil, fmt.Errorf("proxy: %w", err)
			}
			c = uc
		}
		return connectTunnel(ctx, c, addr, px.User)
	}
}

// dialFunc adapts a dial function to proxy.Dialer and proxy.ContextDialer.
type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

func (f dialFunc) Dial(network, addr string) (net.Conn, error) {
	return f(context.Background(), network, addr)
}

func (f dialFunc) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return f(ctx, network, addr)
}

var errProxyRefused = errors.New("proxy refused CONNECT")

// connectTunnel sends CONNECT addr on c and returns the tunnel. c is closed on failure.
func connectTunnel(ctx context.Context, c net.Conn, addr string, user *url.Userinfo) (_ net.Conn, err error) {
	defer func() {
		if err != nil {
			_ = c.Close()
		}
	}()
	if dl, ok := ctx.Deadline(); ok {
		_ = c.SetDeadline(dl)
	}
	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })
	defer stop()

	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: http.Header{},
	}
	if user != nil {
		pass, _ := user.Password()
		req.Header.Set("Proxy-Authorization",
			"Basic "+base64.StdEncoding.EncodeToString([]byte(user.Username()+":"+pass)))
	}
	if err := req.Write(c); err != nil {
		return nil, fmt.Errorf("proxy CONNECT: %w", err)
	}
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, fmt.Errorf("proxy CONNECT: %w", err)
	}
	// The body is not closed: closing it would try to drain the tunnel.
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s", errProxyRefused, resp.Status)
	}
	if !stop() {
		return nil, ctx.Err()
	}
	_ = c.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		return &bufferedConn{Conn: c, r: br}, nil
	}
	return c, nil
}

// bufferedConn is a net.Conn whose first reads come from a bufio.Reader that already holds
// bytes read past a CONNECT response.
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) { return c.r.Read(p) }
