package netpolicy

import (
	"net/netip"
	"testing"
)

func TestForbiddenAddrCoversEveryListedRange(t *testing.T) {
	for _, s := range []string{
		"127.0.0.1", "127.255.0.1", "::1",
		"10.1.2.3", "172.16.0.1", "172.31.255.255", "192.168.1.1", "fc00::1", "fd12::1",
		"169.254.169.254", "fe80::1",
		"0.0.0.0", "0.1.2.3", "::", "224.0.0.1", "239.1.1.1", "ff02::1", "255.255.255.255",
		"100.64.0.1", "100.127.255.255",
		"::ffff:10.0.0.1", "::ffff:127.0.0.1", "::ffff:169.254.169.254",
	} {
		if !ForbiddenAddr(netip.MustParseAddr(s)) {
			t.Errorf("ForbiddenAddr(%s) = false, want true", s)
		}
	}
}

func TestForbiddenAddrAllowsPublicAddresses(t *testing.T) {
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "172.32.0.1", "100.128.0.1", "2606:4700::1111", "::ffff:8.8.8.8"} {
		if ForbiddenAddr(netip.MustParseAddr(s)) {
			t.Errorf("ForbiddenAddr(%s) = true, want false", s)
		}
	}
}

func TestForbiddenHostnames(t *testing.T) {
	for _, h := range []string{"localhost", "LOCALHOST.", "foo.localhost", "reader", "minio", "127.0.0.1", "[::1]", "::ffff:10.0.0.1", ""} {
		if !Forbidden(h) {
			t.Errorf("Forbidden(%q) = false, want true", h)
		}
	}
}

func TestPublicHostnamesAreAllowed(t *testing.T) {
	for _, h := range []string{"example.com", "mops.twse.com.tw", "Example.COM.", "8.8.8.8", "[2606:4700::1111]"} {
		if Forbidden(h) {
			t.Errorf("Forbidden(%q) = true, want false", h)
		}
	}
}
