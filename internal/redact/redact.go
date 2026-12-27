// Package redact turns target URLs into the fields logs may carry (logging.md, Redaction):
// the host and the path, never the query, fragment or userinfo.
package redact

import (
	"net"
	"net/url"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// MaxPath is the longest path logged, in bytes.
const MaxPath = 256

// Target returns the host and path of raw for logging. The host is lower-cased, IDN hosts are
// given in their ASCII (punycode) form and a port is kept. The path is cut to MaxPath bytes on
// a UTF-8 boundary. Query, fragment and userinfo are dropped. A URL that does not parse gives
// "", "".
func Target(raw string) (host, path string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", ""
	}
	return Host(u), Path(u.Path)
}

// Host returns u's host as logged: lower-case ASCII, with its port when it has one.
func Host(u *url.URL) string {
	name, port := u.Hostname(), u.Port()
	if a, err := idna.Lookup.ToASCII(name); err == nil {
		name = a
	}
	name = strings.ToLower(name)
	if port != "" {
		return net.JoinHostPort(name, port)
	}
	return name
}

// Path cuts p to at most MaxPath bytes without splitting a UTF-8 sequence.
func Path(p string) string {
	if len(p) <= MaxPath {
		return p
	}
	cut := MaxPath
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut]
}
