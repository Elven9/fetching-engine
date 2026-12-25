package httpbackend

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"golang.org/x/net/http2"
)

// poolKey identifies a connection pool: connections are shared per (scheme, host, port,
// proxy).
type poolKey struct {
	scheme, host, port, proxy string
}

// roundTrip sends req on a pooled connection for key, or on a new one to a checked ip, and
// returns the response with its body unread. start is called right before the request is
// sent (it arms the response-header deadline).
func (b *Backend) roundTrip(ctx context.Context, req *http.Request, key poolKey, ips []netip.Addr,
	px *url.URL, start func()) (*http.Response, error) {
	// A pooled connection may have been closed by the server while idle. Replayable requests
	// get one more try on another connection.
	for {
		if cc := b.takeH2(key); cc != nil {
			start()
			resp, err := cc.RoundTrip(req)
			if err == nil {
				return resp, nil
			}
			b.dropH2(key, cc)
			if !retryable(ctx, req) {
				return nil, err
			}
			continue
		}
		if pc := b.takeIdle(key); pc != nil {
			start()
			resp, err := b.roundTripH1(pc, req)
			if err == nil {
				return resp, nil
			}
			if !retryable(ctx, req) {
				return nil, err
			}
			continue
		}
		break
	}

	conn, proto, err := b.connect(ctx, key, ips, px)
	if err != nil {
		return nil, err
	}
	start()
	if proto == "h2" {
		cc, err := b.h2.NewClientConn(conn)
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("http2: %w", err)
		}
		b.addH2(key, cc)
		return cc.RoundTrip(req)
	}
	return b.roundTripH1(newH1Conn(conn, key), req)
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

func (b *Backend) takeH2(key poolKey) *http2.ClientConn {
	b.mu.Lock()
	defer b.mu.Unlock()
	ccs := b.h2cc[key]
	live := ccs[:0]
	var pick *http2.ClientConn
	for _, cc := range ccs {
		st := cc.State()
		if st.Closed || st.Closing {
			continue
		}
		live = append(live, cc)
		if pick == nil && cc.CanTakeNewRequest() {
			pick = cc
		}
	}
	clear(ccs[len(live):])
	b.h2cc[key] = live
	return pick
}

func (b *Backend) addH2(key poolKey, cc *http2.ClientConn) {
	b.mu.Lock()
	b.h2cc[key] = append(b.h2cc[key], cc)
	b.mu.Unlock()
}

func (b *Backend) dropH2(key poolKey, cc *http2.ClientConn) {
	b.mu.Lock()
	b.h2cc[key] = slices.DeleteFunc(b.h2cc[key], func(c *http2.ClientConn) bool { return c == cc })
	b.mu.Unlock()
	cc.SetDoNotReuse()
}

// h1Conn is one HTTP/1.1 connection.
type h1Conn struct {
	key       poolKey
	conn      net.Conn
	lr        *io.LimitedReader // bounds the header block while it is read
	br        *bufio.Reader
	bw        *bufio.Writer
	idleSince time.Time
}

func newH1Conn(conn net.Conn, key poolKey) *h1Conn {
	lr := &io.LimitedReader{R: conn, N: math.MaxInt64}
	return &h1Conn{key: key, conn: conn, lr: lr, br: bufio.NewReader(lr), bw: bufio.NewWriter(conn)}
}

func (b *Backend) takeIdle(key poolKey) *h1Conn {
	b.mu.Lock()
	defer b.mu.Unlock()
	pcs := b.idle[key]
	for len(pcs) > 0 {
		pc := pcs[len(pcs)-1]
		pcs[len(pcs)-1] = nil
		pcs = pcs[:len(pcs)-1]
		if time.Since(pc.idleSince) > idleTimeout {
			_ = pc.conn.Close()
			continue
		}
		b.idle[key] = pcs
		return pc
	}
	delete(b.idle, key)
	return nil
}

func (b *Backend) putIdle(pc *h1Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.idle[pc.key]) >= maxIdlePerKey {
		_ = pc.conn.Close()
		return
	}
	pc.idleSince = time.Now()
	b.idle[pc.key] = append(b.idle[pc.key], pc)
}

// aLongTimeAgo is a deadline in the past: setting it unblocks pending reads and writes.
var aLongTimeAgo = time.Unix(1, 0)

// roundTripH1 writes req on pc and reads the response header. The connection is closed on
// failure. The returned body puts the connection back into the pool when it was read to the
// end and the response allows reuse.
//
// req's context bounds the exchange: when it is done (caller cancel or the header/body timer),
// the connection's deadline is set to the past, so a stalled read returns at once.
func (b *Backend) roundTripH1(pc *h1Conn, req *http.Request) (*http.Response, error) {
	stop := context.AfterFunc(req.Context(), func() { _ = pc.conn.SetDeadline(aLongTimeAgo) })
	fail := func(err error) (*http.Response, error) {
		stop()
		_ = pc.conn.Close()
		return nil, err
	}
	if err := req.Write(pc.bw); err != nil {
		return fail(err)
	}
	if err := pc.bw.Flush(); err != nil {
		return fail(err)
	}
	pc.lr.N = maxHeaderBytes
	var resp *http.Response
	for {
		var err error
		resp, err = http.ReadResponse(pc.br, req)
		if err != nil {
			return fail(err)
		}
		// Skip interim responses (100 Continue, 103 Early Hints).
		if resp.StatusCode < 100 || resp.StatusCode >= 200 || resp.StatusCode == http.StatusSwitchingProtocols {
			break
		}
	}
	pc.lr.N = math.MaxInt64
	resp.Body = &h1Body{b: b, pc: pc, rc: resp.Body, stop: stop, reuse: !resp.Close && !req.Close}
	return resp, nil
}

// h1Body is an HTTP/1.1 response body that returns its connection to the pool.
type h1Body struct {
	b      *Backend
	pc     *h1Conn
	rc     io.ReadCloser
	stop   func() bool
	reuse  bool
	eof    bool
	closed bool
}

func (w *h1Body) Read(p []byte) (int, error) {
	n, err := w.rc.Read(p)
	if err == io.EOF {
		w.eof = true
	}
	return n, err
}

// Close never drains: a body that was not read to the end closes the connection.
func (w *h1Body) Close() error {
	if w.closed {
		return nil
	}
	w.closed = true
	live := w.stop() // false when the context already fired and broke the deadline
	if w.eof && w.reuse && live && w.pc.conn.SetDeadline(time.Time{}) == nil {
		w.b.putIdle(w.pc)
		return nil
	}
	return w.pc.conn.Close()
}
