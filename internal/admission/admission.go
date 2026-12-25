package admission

import (
	"net"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strings"

	"golang.org/x/net/publicsuffix"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/netpolicy"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// Admission validates and routes requests against the loaded profile configuration.
type Admission struct {
	cfg *profile.Config // loaded once at startup

	exact    map[string]*profile.Profile // exact match host → profile
	suffixes []suffixEntry               // "*.suffix" entries, longest suffix first
}

type suffixEntry struct {
	suffix  string // ".example.com"
	profile *profile.Profile
}

// New returns an Admission for cfg. cfg must be a loaded, validated Config with a non-nil
// Defaults; it is never modified.
func New(cfg *profile.Config) *Admission {
	a := &Admission{cfg: cfg, exact: map[string]*profile.Profile{}}
	// Iterate in name order so the index does not depend on map order.
	names := make([]string, 0, len(cfg.Profiles))
	for name := range cfg.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		p := cfg.Profiles[name]
		for _, m := range p.Match {
			m = normalizeHost(m)
			if rest, ok := strings.CutPrefix(m, "*."); ok {
				a.suffixes = append(a.suffixes, suffixEntry{suffix: "." + rest, profile: p})
				continue
			}
			if _, dup := a.exact[m]; !dup {
				a.exact[m] = p
			}
		}
	}
	sort.SliceStable(a.suffixes, func(i, j int) bool {
		return len(a.suffixes[i].suffix) > len(a.suffixes[j].suffix)
	})
	return a
}

// Build validates and routes one request. It is pure: no context, no I/O, no side effects.
// Errors are *Error (ErrInvalidRequest, ErrHostForbidden).
func (a *Admission) Build(req FetchRequest) (executor.Task, error) {
	// 1. Normalize the URL and the method.
	nu, err := normalizeURL(req.URL)
	if err != nil {
		return executor.Task{}, err
	}
	method := strings.ToUpper(req.Method)
	if method == "" {
		method = "GET"
	}

	// 2. Resolve the profile.
	prof, matched, err := a.resolve(req.Profile, nu.host)
	if err != nil {
		return executor.Task{}, err
	}

	// 3. Private network check (checkpoint 1).
	if netpolicy.Forbidden(nu.host) {
		return executor.Task{}, &Error{Code: ErrHostForbidden, Field: "url", Msg: "host " + nu.host + " is a private or internal destination"}
	}

	// 4. Validate method and body against the profile.
	if !slices.Contains(prof.Methods, method) {
		return executor.Task{}, invalid("method", "method "+method+" is not allowed by profile "+prof.Name)
	}
	if int64(len(req.Body)) > prof.HTTP.MaxRequestBody {
		return executor.Task{}, invalid("body", "request body exceeds the profile's max_request_body")
	}

	// 5. Route.
	backend := route(method, nu.path, prof)

	// 6. Check the backend's inputs.
	if backend == executor.BackendReader {
		if len(req.Header) > 0 {
			return executor.Task{}, invalid("headers", "headers are not allowed on a Reader-routed request")
		}
		if len(req.Body) > 0 {
			return executor.Task{}, invalid("body", "a body is not allowed on a Reader-routed request")
		}
	}

	return executor.Task{
		RequestID: req.RequestID,
		Attempt:   1,
		URL:       nu.url,
		Method:    method,
		Header:    req.Header,
		Body:      req.Body,
		Backend:   backend,
		Cost:      costClass(backend, prof),          // 7.
		PacingKey: pacingKey(prof, matched, nu.host), // 8.
		Profile:   prof,
	}, nil
}

func invalid(field, msg string) *Error {
	return &Error{Code: ErrInvalidRequest, Field: field, Msg: msg}
}

// normalizedURL is the result of Build step 1.
type normalizedURL struct {
	url  string // the normalized URL
	host string // lowercase, no trailing dot, no brackets, no port
	path string // the raw (escaped) path exactly as given; "" when absent
}

func normalizeURL(raw string) (normalizedURL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return normalizedURL{}, invalid("url", "invalid URL: "+err.Error())
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return normalizedURL{}, invalid("url", "scheme must be http or https")
	}
	if u.Opaque != "" {
		return normalizedURL{}, invalid("url", "URL must have a host")
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return normalizedURL{}, invalid("url", "URL must have a host")
	}

	// Everything after the authority is taken from the raw string so path and query stay
	// byte-for-byte as given; only the fragment is cut.
	rest := raw[strings.Index(raw, "//")+2:]
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		rest = rest[i:]
	} else {
		rest = ""
	}
	rest, _, _ = strings.Cut(rest, "#")
	path, _, _ := strings.Cut(rest, "?")

	hostPort := host
	if strings.Contains(host, ":") {
		hostPort = "[" + host + "]"
	}
	if port := u.Port(); port != "" && !(scheme == "http" && port == "80") && !(scheme == "https" && port == "443") {
		hostPort = net.JoinHostPort(host, port)
	}
	var b strings.Builder
	b.WriteString(scheme)
	b.WriteString("://")
	if u.User != nil {
		b.WriteString(u.User.String())
		b.WriteByte('@')
	}
	b.WriteString(hostPort)
	b.WriteString(rest)
	return normalizedURL{url: b.String(), host: host, path: path}, nil
}

func normalizeHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

// resolve returns the profile for the request and whether it is a file profile (as opposed to
// the defaults).
func (a *Admission) resolve(name, host string) (*profile.Profile, bool, error) {
	if name != "" {
		p, ok := a.cfg.Profiles[name]
		if !ok {
			return nil, false, invalid("profile", "unknown profile "+name)
		}
		return p, true, nil
	}
	if p, ok := a.exact[host]; ok {
		return p, true, nil
	}
	for _, s := range a.suffixes {
		if strings.HasSuffix(host, s.suffix) {
			return s.profile, true, nil
		}
	}
	return a.cfg.Defaults, false, nil
}

func route(method, path string, p *profile.Profile) executor.BackendKind {
	if method != "GET" {
		return executor.BackendHTTP
	}
	last := strings.ToLower(path[strings.LastIndex(path, "/")+1:])
	if strings.HasSuffix(last, ".json") || strings.HasSuffix(last, ".csv") {
		return executor.BackendHTTP
	}
	if p.Routing.Kind == profile.RoutingData {
		return executor.BackendHTTP
	}
	if path == "" {
		path = "/"
	}
	for _, g := range p.Routing.DataPaths {
		if profile.MatchPath(g, path) {
			return executor.BackendHTTP
		}
	}
	return executor.BackendReader
}

func costClass(b executor.BackendKind, p *profile.Profile) executor.CostClass {
	if b == executor.BackendHTTP {
		return executor.CostHTTP
	}
	switch {
	case p.Reader.Engine == "curl",
		p.Reader.RespondTiming == "html",
		p.Reader.RespondTiming == "visible-content":
		return executor.CostLight
	}
	return executor.CostHeavy
}

func pacingKey(p *profile.Profile, matched bool, host string) string {
	if matched {
		if p.Pacing.Key != "" {
			return p.Pacing.Key
		}
		return p.Name
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return "site:" + host
	}
	site, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		// The host is itself a public suffix (or otherwise has no eTLD+1).
		return "site:" + host
	}
	return "site:" + site
}
