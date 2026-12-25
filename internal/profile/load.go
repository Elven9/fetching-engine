package profile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Elven9/fetch-engine/internal/netpolicy"
)

// Load reads and parses the profile file at path. See Parse.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("profile file: %w", err)
	}
	cfg, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("profile file %s: %w", path, err)
	}
	return cfg, nil
}

// Parse parses, merges and validates a profile file (admission.md, Profile File). Keys are
// strict: unknown keys fail. Errors name the offending path (e.g. "profiles.mops.pacing.rate")
// and never contain secret values. An empty document yields the built-in defaults.
func Parse(data []byte) (*Config, error) {
	raw, err := decodeFile(data)
	if err != nil {
		return nil, err
	}
	cfg := &Config{Version: 1, Identities: map[string]Identity{}, Profiles: map[string]*Profile{}}
	if raw == nil {
		cfg.Engine = BuiltinEngine()
		cfg.Defaults = BuiltinDefaults()
		return cfg, nil
	}
	if raw.Version == nil {
		return nil, errors.New("version: missing (must be 1)")
	}
	if *raw.Version != 1 {
		return nil, fmt.Errorf("version: unsupported version %d (must be 1)", *raw.Version)
	}
	if cfg.Engine, err = mergeEngine(raw.Engine); err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(raw.Identities)) {
		if name == "" {
			return nil, errors.New("identities: empty identity name")
		}
		cfg.Identities[name] = toIdentity(raw.Identities[name])
	}

	cfg.Defaults = BuiltinDefaults()
	if d := raw.Defaults; d != nil {
		if d.Match != nil {
			return nil, errors.New("defaults.match: not allowed: the defaults cover unmatched hosts")
		}
		if d.Pacing != nil && d.Pacing.Key != nil {
			return nil, errors.New("defaults.pacing.key: not allowed: unmatched hosts use site:<eTLD+1>")
		}
		if err := applyProfile(cfg.Defaults, d, "defaults"); err != nil {
			return nil, err
		}
	}
	if err := checkIdentity(cfg.Defaults, cfg.Identities, "defaults"); err != nil {
		return nil, err
	}
	if err := checkReader(cfg.Defaults, "defaults"); err != nil {
		return nil, err
	}

	matchOwner := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(raw.Profiles)) {
		path := "profiles." + name
		switch name {
		case "":
			return nil, errors.New("profiles: empty profile name")
		case DefaultName:
			return nil, fmt.Errorf("%s: the name %q is reserved for the built-in defaults", path, DefaultName)
		}
		p := cloneProfile(cfg.Defaults)
		p.Name = name
		p.Pacing.Key = name
		if rp := raw.Profiles[name]; rp != nil {
			if err := applyProfile(p, rp, path); err != nil {
				return nil, err
			}
		}
		if err := checkIdentity(p, cfg.Identities, path); err != nil {
			return nil, err
		}
		if err := checkReader(p, path); err != nil {
			return nil, err
		}
		for i, m := range p.Match {
			if other, dup := matchOwner[m]; dup {
				return nil, fmt.Errorf("%s.match[%d]: %q is already matched by profile %q", path, i, m, other)
			}
			matchOwner[m] = name
		}
		cfg.Profiles[name] = p
	}
	if err := checkPacingKeys(cfg.Profiles); err != nil {
		return nil, err
	}
	return cfg, nil
}

// checkReader rejects Reader option combinations the pinned Reader image refuses. It runs on
// the effective (merged) profile, so a combination split across defaults and a profile is
// caught too.
func checkReader(p *Profile, path string) error {
	if p.Reader.Engine == "browser" && p.Reader.RespondWith == "html" {
		return fmt.Errorf("%s.reader: engine browser with respond_with html is not allowed: Reader refuses it (500 Not implemented); leave engine unpinned or use curl", path)
	}
	return nil
}

// decodeFile decodes data strictly. It returns nil for an empty document.
func decodeFile(data []byte) (*rawFile, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, nil
	}
	var raw rawFile
	if err := decodeNode(root, reflect.ValueOf(&raw).Elem(), ""); err != nil {
		return nil, err
	}
	// Backstop: the yaml library's own strict decode must agree with decodeNode.
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var check rawFile
	if err := dec.Decode(&check); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("invalid profile file: %w", err)
	}
	return &raw, nil
}

func mergeEngine(r *rawEngine) (Engine, error) {
	e := BuiltinEngine()
	if r == nil {
		return e, nil
	}
	if r.TLS != nil && r.TLS.Hello != nil {
		switch h := *r.TLS.Hello; h {
		case HelloChrome, HelloFirefox:
			e.TLS.Hello = h
		default:
			return e, fmt.Errorf("engine.tls.hello: %q is not one of chrome, firefox", h)
		}
	}
	if q := r.Queue; q != nil {
		if err := setPositive(&e.Queue.MaxTotal, q.MaxTotal, "engine.queue.max_total"); err != nil {
			return e, err
		}
		if err := setPositive(&e.Queue.MaxPerKey, q.MaxPerKey, "engine.queue.max_per_key"); err != nil {
			return e, err
		}
	}
	if p := r.Pools; p != nil {
		if p.HTTP != nil {
			if err := setPositive(&e.Pools.HTTP.MaxInflight, p.HTTP.MaxInflight, "engine.pools.http.max_inflight"); err != nil {
				return e, err
			}
		}
		if rp := p.Reader; rp != nil {
			if err := setPositive(&e.Pools.Reader.Capacity, rp.Capacity, "engine.pools.reader.capacity"); err != nil {
				return e, err
			}
			if w := rp.Weights; w != nil {
				if err := setPositive(&e.Pools.Reader.Weights.Light, w.Light, "engine.pools.reader.weights.light"); err != nil {
					return e, err
				}
				if err := setPositive(&e.Pools.Reader.Weights.Heavy, w.Heavy, "engine.pools.reader.weights.heavy"); err != nil {
					return e, err
				}
			}
			if err := setDuration(&e.Pools.Reader.StarvationAfter, rp.StarvationAfter, "engine.pools.reader.starvation_after"); err != nil {
				return e, err
			}
		}
	}
	return e, nil
}

func toIdentity(r *rawIdentity) Identity {
	if r == nil {
		return Identity{}
	}
	return Identity{
		Cookies:   r.Cookies,
		Headers:   r.Headers,
		UserAgent: r.UserAgent,
		Locale:    r.Locale,
		ProxyURL:  r.ProxyURL,
	}
}

// applyProfile merges r over p field by field. Lists replace, they don't append.
func applyProfile(p *Profile, r *rawProfile, path string) error {
	if r.Match != nil {
		m, err := parseMatch(r.Match, path+".match")
		if err != nil {
			return err
		}
		p.Match = m
	}
	if r.Methods != nil {
		p.Methods = make([]string, len(r.Methods))
		for i, m := range r.Methods {
			m = strings.ToUpper(strings.TrimSpace(m))
			if m == "" {
				return fmt.Errorf("%s.methods[%d]: empty method", path, i)
			}
			p.Methods[i] = m
		}
	}
	if r.Identity != nil {
		p.Identity = *r.Identity
	}
	if err := applyPacing(&p.Pacing, r.Pacing, path+".pacing"); err != nil {
		return err
	}
	if err := applyRouting(&p.Routing, r.Routing, path+".routing"); err != nil {
		return err
	}
	if err := applyReader(&p.Reader, r.Reader, path+".reader"); err != nil {
		return err
	}
	if err := applyHTTP(&p.HTTP, r.HTTP, path+".http"); err != nil {
		return err
	}
	if err := applyRetry(&p.Retry, r.Retry, path+".retry"); err != nil {
		return err
	}
	if r.Session != nil && r.Session.LoginURL != nil {
		p.Session.LoginURL = *r.Session.LoginURL
	}
	return nil
}

func applyPacing(p *Pacing, r *rawPacing, path string) error {
	if r == nil {
		return nil
	}
	if r.Rate != nil {
		rate, err := parseRate(*r.Rate)
		if err != nil {
			return fmt.Errorf("%s.rate: %w", path, err)
		}
		p.Rate = rate
	}
	if err := setPositive(&p.Burst, r.Burst, path+".burst"); err != nil {
		return err
	}
	if err := setPositive(&p.MaxInflight, r.MaxInflight, path+".max_inflight"); err != nil {
		return err
	}
	if r.Key != nil {
		if *r.Key == "" {
			return fmt.Errorf("%s.key: must not be empty", path)
		}
		p.Key = *r.Key
	}
	return nil
}

func applyRouting(p *Routing, r *rawRouting, path string) error {
	if r == nil {
		return nil
	}
	if r.Kind != nil {
		switch k := *r.Kind; k {
		case RoutingAuto, RoutingData:
			p.Kind = k
		default:
			return fmt.Errorf("%s.kind: %q is not one of auto, data", path, k)
		}
	}
	if r.DataPaths != nil {
		for i, g := range r.DataPaths {
			if err := ValidatePathGlob(g); err != nil {
				return fmt.Errorf("%s.data_paths[%d]: %w", path, i, err)
			}
		}
		p.DataPaths = slices.Clone(r.DataPaths)
	}
	return nil
}

func applyReader(p *ReaderOptions, r *rawReader, path string) error {
	if r == nil {
		return nil
	}
	setString(&p.Engine, r.Engine)
	setString(&p.RespondTiming, r.RespondTiming)
	if r.RespondWith != nil {
		switch w := *r.RespondWith; w {
		case "markdown", "html", "text":
			p.RespondWith = w
		default:
			return fmt.Errorf("%s.respond_with: %q is not one of markdown, html, text", path, w)
		}
	}
	if r.TargetSelector != nil {
		p.TargetSelector = slices.Clone([]string(r.TargetSelector))
	}
	if r.RemoveSelector != nil {
		p.RemoveSelector = slices.Clone([]string(r.RemoveSelector))
	}
	if r.WaitForSelector != nil {
		p.WaitForSelector = slices.Clone([]string(r.WaitForSelector))
	}
	if m := r.Markdown; m != nil {
		setString(&p.Markdown.HeadingStyle, m.HeadingStyle)
		setString(&p.Markdown.HR, m.HR)
		setString(&p.Markdown.BulletListMarker, m.BulletListMarker)
		setString(&p.Markdown.EmDelimiter, m.EmDelimiter)
		setString(&p.Markdown.StrongDelimiter, m.StrongDelimiter)
		setString(&p.Markdown.LinkStyle, m.LinkStyle)
		setString(&p.Markdown.LinkReferenceStyle, m.LinkReferenceStyle)
	}
	return setDuration(&p.Timeout, r.Timeout, path+".timeout")
}

func applyHTTP(p *HTTPOptions, r *rawHTTP, path string) error {
	if r == nil {
		return nil
	}
	if err := setDuration(&p.Timeout, r.Timeout, path+".timeout"); err != nil {
		return err
	}
	if err := setSize(&p.MaxBody, r.MaxBody, path+".max_body"); err != nil {
		return err
	}
	if err := setSize(&p.MaxRequestBody, r.MaxRequestBody, path+".max_request_body"); err != nil {
		return err
	}
	if r.FollowRedirects != nil {
		if *r.FollowRedirects < 0 {
			return fmt.Errorf("%s.follow_redirects: must not be negative", path)
		}
		p.FollowRedirects = *r.FollowRedirects
	}
	setString(&p.UserAgent, r.UserAgent)
	return nil
}

// retryable are the retry.on error classes retrying can help (executor.md, Error Classes).
var retryable = map[string]bool{
	"backend_unavailable": true,
	"target_unreachable":  true,
	"target_timeout":      true,
}

// notRetryable are error classes retrying can't help; listing them fails the load.
var notRetryable = map[string]bool{
	"canceled":         true,
	"internal":         true,
	"target_forbidden": true,
	"body_too_large":   true,
	"reader_contract":  true,
}

func applyRetry(p *Retry, r *rawRetry, path string) error {
	if r == nil {
		return nil
	}
	if err := setPositive(&p.MaxAttempts, r.MaxAttempts, path+".max_attempts"); err != nil {
		return err
	}
	if r.Backoff != nil {
		switch b := *r.Backoff; b {
		case BackoffExponential, BackoffConstant:
			p.Backoff = b
		default:
			return fmt.Errorf("%s.backoff: %q is not one of exponential, constant", path, b)
		}
	}
	if err := setDuration(&p.Base, r.Base, path+".base"); err != nil {
		return err
	}
	if err := setDuration(&p.Max, r.Max, path+".max"); err != nil {
		return err
	}
	if r.On != nil {
		for i, c := range r.On {
			switch {
			case retryable[c] || isStatusCode(c):
			case notRetryable[c]:
				return fmt.Errorf("%s.on[%d]: %q can't be retried: retrying it can't help", path, i, c)
			default:
				return fmt.Errorf("%s.on[%d]: %q is not a retryable error class or a status code 100-599", path, i, c)
			}
		}
		p.On = slices.Clone(r.On)
	}
	return nil
}

func isStatusCode(s string) bool {
	if len(s) != 3 {
		return false
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 100 && n <= 599
}

// parseMatch normalizes match entries (lowercase, no trailing dot) and validates them: an exact
// host or "*.suffix", never "*" and never a forbidden host.
func parseMatch(entries []string, path string) ([]string, error) {
	out := make([]string, len(entries))
	for i, e := range entries {
		p := fmt.Sprintf("%s[%d]", path, i)
		m := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(e)), ".")
		switch {
		case m == "":
			return nil, fmt.Errorf("%s: empty match entry", p)
		case m == "*":
			return nil, fmt.Errorf("%s: \"*\" is not allowed: the built-in defaults cover unmatched hosts", p)
		case strings.ContainsAny(m, "/?#@ \t") || (strings.Contains(m, ":") && !isIPLiteral(m)):
			return nil, fmt.Errorf("%s: %q must be a host or *.suffix, not a URL", p, e)
		}
		host, wildcard := strings.CutPrefix(m, "*.")
		if strings.Contains(host, "*") || host == "" {
			return nil, fmt.Errorf("%s: %q: a wildcard is only allowed as a leading \"*.\"", p, e)
		}
		if forbiddenMatch(host, wildcard) {
			return nil, fmt.Errorf("%s: %q is a forbidden host (private network policy)", p, e)
		}
		out[i] = m
	}
	return out, nil
}

// forbiddenMatch applies the Private Network Policy to a match entry. For "*.suffix" the suffix
// is checked, except that a single-label suffix ("*.com") is a public suffix, not a single-label
// host, so only "localhost" is forbidden there.
func forbiddenMatch(host string, wildcard bool) bool {
	if wildcard && !strings.Contains(host, ".") {
		return host == "localhost"
	}
	return netpolicy.Forbidden(host)
}

func isIPLiteral(s string) bool {
	_, err := netip.ParseAddr(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	return err == nil
}

func checkIdentity(p *Profile, ids map[string]Identity, path string) error {
	if p.Identity == "" {
		return nil
	}
	if _, ok := ids[p.Identity]; !ok {
		return fmt.Errorf("%s.identity: identity %q is not defined", path, p.Identity)
	}
	return nil
}

// checkPacingKeys fails when profiles sharing a pacing key differ in limits: one bucket can't
// have two limits.
func checkPacingKeys(profiles map[string]*Profile) error {
	first := map[string]*Profile{}
	for _, name := range slices.Sorted(maps.Keys(profiles)) {
		p := profiles[name]
		f, ok := first[p.Pacing.Key]
		if !ok {
			first[p.Pacing.Key] = p
			continue
		}
		a, b := f.Pacing, p.Pacing
		if a.Rate != b.Rate || a.Burst != b.Burst || a.MaxInflight != b.MaxInflight {
			return fmt.Errorf("profiles.%s.pacing: shares key %q with profile %q but differs in rate, burst or max_inflight", name, p.Pacing.Key, f.Name)
		}
	}
	return nil
}

func cloneProfile(p *Profile) *Profile {
	c := *p
	c.Match = slices.Clone(p.Match)
	c.Methods = slices.Clone(p.Methods)
	c.Routing.DataPaths = slices.Clone(p.Routing.DataPaths)
	c.Reader.TargetSelector = slices.Clone(p.Reader.TargetSelector)
	c.Reader.RemoveSelector = slices.Clone(p.Reader.RemoveSelector)
	c.Reader.WaitForSelector = slices.Clone(p.Reader.WaitForSelector)
	c.Retry.On = slices.Clone(p.Retry.On)
	return &c
}

func setString(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}

func setPositive(dst *int, v *int, path string) error {
	if v == nil {
		return nil
	}
	if *v < 1 {
		return fmt.Errorf("%s: must be at least 1", path)
	}
	*dst = *v
	return nil
}

func setDuration(dst *time.Duration, v *string, path string) error {
	if v == nil {
		return nil
	}
	d, err := parseDuration(*v)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	*dst = d
	return nil
}

func setSize(dst *int64, v *string, path string) error {
	if v == nil {
		return nil
	}
	n, err := parseSize(*v)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	*dst = n
	return nil
}
