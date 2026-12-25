package httpbackend

import (
	"net/http"
	"net/netip"
	"testing"

	"github.com/Elven9/fetch-engine/internal/executor"
)

func TestResolvedPrivateIPIsTargetForbidden(t *testing.T) {
	e := newEnv(t)
	e.net.resolveOnly("internal.test.example", "10.1.2.3")

	_, err := e.fetch(executor.Request{URL: "https://internal.test.example/"})

	wantClass(t, err, executor.ClassTargetForbidden)
	if n := e.net.dials.Load(); n != 0 {
		t.Fatalf("dialed %d times, want 0", n)
	}
}

func TestAnyForbiddenResolvedIPIsTargetForbidden(t *testing.T) {
	e := newEnv(t)
	e.net.resolveOnly("mixed.test.example", h2IP, "192.168.1.1")

	_, err := e.fetch(executor.Request{URL: "https://mixed.test.example/"})

	wantClass(t, err, executor.ClassTargetForbidden)
	if n := e.net.dials.Load(); n != 0 {
		t.Fatalf("dialed %d times, want 0", n)
	}
}

func TestLiteralForbiddenIPIsTargetForbidden(t *testing.T) {
	for _, u := range []string{
		"https://127.0.0.1:8443/",
		"http://169.254.169.254/latest/meta-data",
		"https://[::1]/",
		"https://[::ffff:10.0.0.1]/",
	} {
		t.Run(u, func(t *testing.T) {
			e := newEnv(t)
			_, err := e.fetch(executor.Request{URL: u})
			wantClass(t, err, executor.ClassTargetForbidden)
			if n := e.net.dials.Load(); n != 0 {
				t.Fatalf("dialed %d times, want 0", n)
			}
		})
	}
}

func TestForbiddenIPIsRefusedThroughProxy(t *testing.T) {
	e := newEnv(t)
	e.net.resolveOnly("internal.test.example", "10.1.2.3")
	p := newConnectProxy(t, e.net, false)

	_, err := e.fetch(executor.Request{
		URL:      "https://internal.test.example/",
		Identity: executor.ResolvedIdentity{ProxyURL: "http://" + p.ln.Addr().String()},
	})

	wantClass(t, err, executor.ClassTargetForbidden)
	if targets, _ := p.seen(); len(targets) != 0 {
		t.Fatalf("proxy saw %v", targets)
	}
}

// rebinding answers a public IP on the first lookup and a private one afterwards.
func rebinding(n int) []netip.Addr {
	if n == 0 {
		return []netip.Addr{netip.MustParseAddr(h2IP)}
	}
	return []netip.Addr{netip.MustParseAddr("10.0.0.5")}
}

func TestRebindingOnRedirectHopIsTargetForbidden(t *testing.T) {
	e := newEnv(t)
	rec := &recorder{}
	o := newTLSOrigin(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	e.net.addHost(h2Host, h2IP, o.addr())
	e.net.rebindHost(h2Host, rebinding)

	_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/start"})

	wantClass(t, err, executor.ClassTargetForbidden)
	if got := len(rec.all()); got != 1 {
		t.Fatalf("origin served %d requests, want 1", got)
	}
}

func TestRebindingOnNextRequestIsTargetForbidden(t *testing.T) {
	e := newEnv(t)
	o := newTLSOrigin(t, true, okHandler(&recorder{}))
	e.net.addHost(h2Host, h2IP, o.addr())
	e.net.rebindHost(h2Host, rebinding)

	e.mustFetch(executor.Request{URL: "https://" + h2Host + "/"})
	_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/"})

	wantClass(t, err, executor.ClassTargetForbidden)
}

func TestRedirectToForbiddenLiteralIPIsTargetForbidden(t *testing.T) {
	e := newEnv(t)
	o := newTLSOrigin(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
	}))
	e.net.addHost(h2Host, h2IP, o.addr())

	_, err := e.fetch(executor.Request{URL: "https://" + h2Host + "/"})

	wantClass(t, err, executor.ClassTargetForbidden)
}
