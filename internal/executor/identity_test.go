package executor

import (
	"strings"
	"testing"

	"github.com/Elven9/fetch-engine/internal/profile"
)

func TestSecretReferencesAreResolved(t *testing.T) {
	ids := map[string]profile.Identity{"mops-session": {
		Cookies:  map[string]string{"JSESSIONID": "secret://mops/jsessionid"},
		Headers:  map[string]string{"x-token": "secret://mops/token"},
		ProxyURL: "secret://proxy",
	}}
	secrets := map[string]string{"mops/jsessionid": "ABC==", "mops/token": "tok", "proxy": "http://u:p@proxy:8080"}
	p, err := NewIdentityProvider(ids, secrets)
	if err != nil {
		t.Fatal(err)
	}
	r := p.Identity("mops-session")
	if r.Name != "mops-session" || len(r.Cookies) != 1 || r.Cookies[0].Name != "JSESSIONID" || r.Cookies[0].Value != "ABC==" {
		t.Fatalf("cookies = %+v", r.Cookies)
	}
	if r.Headers.Get("X-Token") != "tok" || r.ProxyURL != "http://u:p@proxy:8080" {
		t.Fatalf("identity = %+v", r)
	}
}

func TestNonReferenceValuesAreLiteral(t *testing.T) {
	ids := map[string]profile.Identity{"a": {
		Cookies:   map[string]string{"c": "plain"},
		Headers:   map[string]string{"X-A": "literal"},
		UserAgent: "secret://ua",
		Locale:    "zh-TW",
		ProxyURL:  "socks5://proxy:1080",
	}}
	p, err := NewIdentityProvider(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := p.Identity("a")
	if r.Cookies[0].Value != "plain" || r.Headers.Get("X-A") != "literal" || r.UserAgent != "secret://ua" || r.Locale != "zh-TW" || r.ProxyURL != "socks5://proxy:1080" {
		t.Fatalf("identity = %+v", r)
	}
}

func TestMissingSecretFailsNamingTheReference(t *testing.T) {
	ids := map[string]profile.Identity{"mops-session": {Cookies: map[string]string{"JSESSIONID": "secret://mops/jsessionid"}}}
	_, err := NewIdentityProvider(ids, map[string]string{"other": "hunter2"})
	if err == nil {
		t.Fatal("NewIdentityProvider succeeded")
	}
	want := "identity mops-session: cookies.JSESSIONID: secret://mops/jsessionid not found"
	if err.Error() != want {
		t.Fatalf("err = %q, want %q", err, want)
	}
}

func TestMissingProxySecretFails(t *testing.T) {
	_, err := NewIdentityProvider(map[string]profile.Identity{"a": {ProxyURL: "secret://p"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "proxy_url: secret://p") {
		t.Fatalf("err = %v", err)
	}
}

func TestCookiesAreSortedByName(t *testing.T) {
	ids := map[string]profile.Identity{"a": {Cookies: map[string]string{"z": "1", "a": "2", "m": "3"}}}
	p, err := NewIdentityProvider(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range p.Identity("a").Cookies {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "a,m,z" {
		t.Fatalf("names = %v", names)
	}
}

func TestHeaderNamesAreCanonical(t *testing.T) {
	ids := map[string]profile.Identity{"a": {Headers: map[string]string{"x-api-key": "k"}}}
	p, err := NewIdentityProvider(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v := p.Identity("a").Headers["X-Api-Key"]; len(v) != 1 || v[0] != "k" {
		t.Fatalf("headers = %v", p.Identity("a").Headers)
	}
}

func TestUnknownIdentityIsEmptyWithName(t *testing.T) {
	p, err := NewIdentityProvider(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := p.Identity("ghost")
	if r.Name != "ghost" || r.Cookies != nil || r.Headers != nil || r.ProxyURL != "" {
		t.Fatalf("identity = %+v", r)
	}
}

func TestIdentityCopiesCannotChangeTheProvider(t *testing.T) {
	ids := map[string]profile.Identity{"a": {Cookies: map[string]string{"c": "1"}, Headers: map[string]string{"X-A": "1"}}}
	p, err := NewIdentityProvider(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := p.Identity("a")
	r.Cookies[0].Value = "changed"
	r.Headers.Set("X-A", "changed")
	again := p.Identity("a")
	if again.Cookies[0].Value != "1" || again.Headers.Get("X-A") != "1" {
		t.Fatalf("identity changed: %+v", again)
	}
}
