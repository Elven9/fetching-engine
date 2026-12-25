// Package netpolicy is the Private Network Policy (admission.md): requests to internal
// addresses are always forbidden. Admission checks literal hosts; the HTTP backend checks every
// resolved IP at connect time.
package netpolicy

import (
	"net/netip"
	"strings"
)

var forbiddenPrefixes = func() []netip.Prefix {
	var ps []netip.Prefix
	for _, s := range []string{
		"127.0.0.0/8", "::1/128", // loopback
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7", // private
		"169.254.0.0/16", "fe80::/10", // link-local
		"0.0.0.0/8", "::/128", "224.0.0.0/4", "ff00::/8", "255.255.255.255/32", // unspecified, multicast, broadcast
		"100.64.0.0/10", // CGNAT
	} {
		ps = append(ps, netip.MustParsePrefix(s))
	}
	return ps
}()

// ForbiddenAddr reports whether ip is a forbidden destination. IPv4-mapped IPv6 addresses are
// checked as their IPv4 form. An invalid address is forbidden.
func ForbiddenAddr(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap().WithZone("")
	for _, p := range forbiddenPrefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Forbidden reports whether a URL host (no port; IPv6 with or without brackets) is forbidden:
// a forbidden literal IP, localhost, *.localhost, or any single-label name. Hostnames are
// compared case-insensitively and a trailing dot is ignored.
func Forbidden(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return true
	}
	if ip, err := netip.ParseAddr(h); err == nil {
		return ForbiddenAddr(ip)
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	return !strings.Contains(h, ".")
}
