package httpbackend

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"sync/atomic"
	"time"

	utls "github.com/refraction-networking/utls"
)

// h2PingTimeout is how long an h2 connection may stay silent before a health-check ping.
const h2PingTimeout = 30 * time.Second

// newTransport returns the net/http Transport the backend makes its connections with
// (Transport.NewClientConn). It is never used to round-trip requests itself: the backend pools
// the connections per (scheme, host, port, proxy) and handles redirects, with no cookie jar.
//
// The Transport never sees a proxy (Transport.Proxy stays nil): its dialers reach the checked
// target IPs themselves, through the identity's proxy if any, and run uTLS. net/http then
// picks the protocol from the ALPN result of the uTLS connection: its bundled HTTP/2 for h2,
// HTTP/1.1 otherwise.
func (b *Backend) newTransport() *http.Transport {
	var protos http.Protocols
	protos.SetHTTP1(true)
	protos.SetHTTP2(true)
	return &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return b.dialTarget(ctx, "http", addr)
		},
		DialTLSContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return b.dialTarget(ctx, "https", addr)
		},
		Protocols: &protos,
		// The body is returned as the target sent it; nothing is requested or decoded behind
		// the caller's back.
		DisableCompression:     true,
		IdleConnTimeout:        idleTimeout,
		MaxResponseHeaderBytes: maxHeaderBytes,
		HTTP2:                  &http.HTTP2Config{SendPingTimeout: h2PingTimeout},
	}
}

// poolKey identifies a connection pool: connections are shared per (scheme, host, port,
// proxy).
type poolKey struct {
	scheme, host, port, proxy string
}

// pooledConn is one pooled connection, HTTP/1.1 or h2.
type pooledConn struct {
	cc *http.ClientConn
	// idleSince is when the connection last had no request in flight (Unix nanoseconds).
	idleSince atomic.Int64
}

// dialTarget is what a new connection is dialed to: the checked IPs of host, through px if
// set. It reaches the Transport's dialers in the context.
type dialTarget struct {
	host string
	ips  []netip.Addr
	px   *url.URL
}

type dialTargetKey struct{}

var errNoDialTarget = errors.New("httpbackend: dial without checked target IPs")

// dialTarget opens a new connection for addr (host:port) to one of the checked IPs in ctx.
func (b *Backend) dialTarget(ctx context.Context, scheme, addr string) (net.Conn, error) {
	dt, ok := ctx.Value(dialTargetKey{}).(*dialTarget)
	if !ok || len(dt.ips) == 0 {
		return nil, errNoDialTarget
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	return b.connect(ctx, scheme, dt.host, port, dt.ips, dt.px)
}

// roundTrip sends req on a pooled connection for key, or on a new one to a checked IP of dt,
// and returns the response with its body unread. start is called right before the request is
// sent (it arms the response-header deadline).
func (b *Backend) roundTrip(ctx context.Context, req *http.Request, key poolKey, dt *dialTarget,
	start func()) (*http.Response, error) {
	// A pooled connection may have been closed by the server while idle. Replayable requests
	// get one more try on another connection.
	for {
		pc := b.take(key)
		if pc == nil {
			break
		}
		start()
		resp, err := pc.cc.RoundTrip(req)
		if err == nil {
			return resp, nil
		}
		b.drop(key, pc)
		if !retryable(ctx, req) {
			return nil, err
		}
	}

	cc, err := b.transport.NewClientConn(context.WithValue(ctx, dialTargetKey{}, dt), key.scheme,
		net.JoinHostPort(key.host, key.port))
	if err != nil {
		return nil, err
	}
	pc := &pooledConn{cc: cc}
	pc.idleSince.Store(time.Now().UnixNano())
	cc.SetStateHook(func(cc *http.ClientConn) {
		if cc.InFlight() == 0 {
			pc.idleSince.Store(time.Now().UnixNano())
		}
	})
	if err := cc.Reserve(); err != nil {
		_ = cc.Close()
		return nil, err
	}
	b.add(key, pc)
	start()
	resp, err := cc.RoundTrip(req)
	if err != nil {
		b.drop(key, pc)
		return nil, err
	}
	return resp, nil
}

// retryable reports whether req may be sent again after a pooled connection failed.
func retryable(ctx context.Context, req *http.Request) bool {
	if ctx.Err() != nil {
		return false
	}
	switch req.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
	default:
		return false
	}
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return false
		}
		body, err := req.GetBody()
		if err != nil {
			return false
		}
		req.Body = body
	}
	return true
}

// take reserves a request slot on a pooled connection for key: an idle HTTP/1.1 connection or
// an h2 connection with a free stream. On the way it closes connections that failed, stayed
// idle longer than idleTimeout, or exceed maxIdlePerKey idle ones.
func (b *Backend) take(key poolKey) *pooledConn {
	now := time.Now().UnixNano()
	var closing []*http.ClientConn
	defer func() {
		for _, cc := range closing {
			_ = cc.Close()
		}
	}()
	b.mu.Lock()
	defer b.mu.Unlock()
	pcs := b.pool[key]
	live := pcs[:0]
	var pick *pooledConn
	idle := 0
	for _, pc := range pcs {
		if pc.cc.Err() != nil {
			closing = append(closing, pc.cc)
			continue
		}
		if pc.cc.InFlight() == 0 {
			if time.Duration(now-pc.idleSince.Load()) > idleTimeout {
				closing = append(closing, pc.cc)
				continue
			}
			if pick == nil && pc.cc.Reserve() == nil {
				pick = pc
			} else if idle++; idle > maxIdlePerKey {
				closing = append(closing, pc.cc)
				continue
			}
		} else if pick == nil && pc.cc.Reserve() == nil {
			pick = pc
		}
		live = append(live, pc)
	}
	clear(pcs[len(live):])
	if len(live) == 0 {
		delete(b.pool, key)
	} else {
		b.pool[key] = live
	}
	return pick
}

func (b *Backend) add(key poolKey, pc *pooledConn) {
	b.mu.Lock()
	b.pool[key] = append(b.pool[key], pc)
	b.mu.Unlock()
}

// drop removes pc from the pool after a failed request. It is closed unless other requests
// still use it (h2), which then finish on it.
func (b *Backend) drop(key poolKey, pc *pooledConn) {
	b.mu.Lock()
	b.pool[key] = slices.DeleteFunc(b.pool[key], func(p *pooledConn) bool { return p == pc })
	if len(b.pool[key]) == 0 {
		delete(b.pool, key)
	}
	b.mu.Unlock()
	if pc.cc.Err() != nil || pc.cc.InFlight() == 0 {
		_ = pc.cc.Close()
	}
}

// utlsConn lets net/http see a uTLS connection's state as a crypto/tls one. net/http reads the
// negotiated ALPN protocol from it to run HTTP/2 over the connection.
type utlsConn struct {
	*utls.UConn
}

func (c *utlsConn) ConnectionState() tls.ConnectionState {
	s := c.UConn.ConnectionState()
	return tls.ConnectionState{
		Version:                     s.Version,
		HandshakeComplete:           s.HandshakeComplete,
		DidResume:                   s.DidResume,
		CipherSuite:                 s.CipherSuite,
		NegotiatedProtocol:          s.NegotiatedProtocol,
		ServerName:                  s.ServerName,
		PeerCertificates:            s.PeerCertificates,
		VerifiedChains:              s.VerifiedChains,
		SignedCertificateTimestamps: s.SignedCertificateTimestamps,
		OCSPResponse:                s.OCSPResponse,
		TLSUnique:                   s.TLSUnique,
	}
}
