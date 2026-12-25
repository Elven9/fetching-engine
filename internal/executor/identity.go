package executor

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/Elven9/fetch-engine/internal/profile"
)

// SecretPrefix starts a reference into the secrets file.
const SecretPrefix = "secret://"

// NewIdentityProvider resolves every identity's secret:// references (in cookie and header
// values and in proxy_url) once. A reference to a missing key fails, naming the reference and
// never a value. Other values, user_agent and locale are literals.
func NewIdentityProvider(ids map[string]profile.Identity, secrets map[string]string) (IdentityProvider, error) {
	p := staticIdentities{}
	names := make([]string, 0, len(ids))
	for name := range ids {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		r, err := resolveIdentity(name, ids[name], secrets)
		if err != nil {
			return nil, err
		}
		p[name] = r
	}
	return p, nil
}

func resolveIdentity(name string, id profile.Identity, secrets map[string]string) (ResolvedIdentity, error) {
	r := ResolvedIdentity{Name: name, UserAgent: id.UserAgent, Locale: id.Locale}
	resolve := func(field, v string) (string, error) {
		key, ok := strings.CutPrefix(v, SecretPrefix)
		if !ok {
			return v, nil
		}
		s, found := secrets[key]
		if !found {
			return "", fmt.Errorf("identity %s: %s: %s not found", name, field, v)
		}
		return s, nil
	}

	cookieNames := sortedKeys(id.Cookies)
	if len(cookieNames) > 0 {
		r.Cookies = make([]*http.Cookie, 0, len(cookieNames))
	}
	for _, c := range cookieNames {
		v, err := resolve("cookies."+c, id.Cookies[c])
		if err != nil {
			return ResolvedIdentity{}, err
		}
		r.Cookies = append(r.Cookies, &http.Cookie{Name: c, Value: v})
	}

	headerNames := sortedKeys(id.Headers)
	if len(headerNames) > 0 {
		r.Headers = http.Header{}
	}
	for _, h := range headerNames {
		v, err := resolve("headers."+h, id.Headers[h])
		if err != nil {
			return ResolvedIdentity{}, err
		}
		r.Headers.Add(h, v)
	}

	proxy, err := resolve("proxy_url", id.ProxyURL)
	if err != nil {
		return ResolvedIdentity{}, err
	}
	r.ProxyURL = proxy
	return r, nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// staticIdentities is the resolved identities by name.
type staticIdentities map[string]ResolvedIdentity

// Identity returns a copy of the named identity, so callers can't change the shared one. An
// unknown name gives an empty identity with only Name set.
func (s staticIdentities) Identity(name string) ResolvedIdentity {
	r, ok := s[name]
	if !ok {
		return ResolvedIdentity{Name: name}
	}
	if r.Cookies != nil {
		cookies := make([]*http.Cookie, len(r.Cookies))
		for i, c := range r.Cookies {
			cc := *c
			cookies[i] = &cc
		}
		r.Cookies = cookies
	}
	r.Headers = r.Headers.Clone()
	return r
}
