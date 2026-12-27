package redact_test

import (
	"strings"
	"testing"

	"github.com/Elven9/fetch-engine/internal/redact"
)

func TestTargetKeepsOnlyHostAndPath(t *testing.T) {
	long := "/" + strings.Repeat("a", 300)
	cases := []struct {
		name, raw, host, path string
	}{
		{"plain", "https://mops.twse.com.tw/mops/web/t05st01", "mops.twse.com.tw", "/mops/web/t05st01"},
		{"query and fragment dropped", "https://example.com/a?token=s3cret#frag", "example.com", "/a"},
		{"userinfo dropped", "https://user:pass@example.com/p", "example.com", "/p"},
		{"port kept", "http://example.com:8443/p", "example.com:8443", "/p"},
		{"host lower-cased", "https://Example.COM/P", "example.com", "/P"},
		{"IDN host in punycode", "https://bücher.example/x", "xn--bcher-kva.example", "/x"},
		{"long path cut", "https://example.com" + long, "example.com", long[:redact.MaxPath]},
		{"empty path", "https://example.com", "example.com", ""},
		{"unparsable", "http://[::1", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			host, path := redact.Target(c.raw)
			if host != c.host || path != c.path {
				t.Errorf("Target(%q) = %q, %q; want %q, %q", c.raw, host, path, c.host, c.path)
			}
		})
	}
}

func TestPathCutsOnRuneBoundary(t *testing.T) {
	p := "/" + strings.Repeat("a", redact.MaxPath-2) + "語" // 3-byte rune straddles the limit
	got := redact.Path(p)
	if len(got) > redact.MaxPath || !strings.HasSuffix(got, "a") {
		t.Errorf("Path cut to %d bytes ending %q; want ≤ %d ending before the rune", len(got), got[len(got)-1:], redact.MaxPath)
	}
}
