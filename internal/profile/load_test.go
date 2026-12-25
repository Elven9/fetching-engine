package profile

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const planExample = `
version: 1

engine:
  tls: { hello: chrome }
  queue: { max_total: 10000, max_per_key: 500 }
  pools:
    http:   { max_inflight: 32 }
    reader: { capacity: 8, weights: { light: 1, heavy: 3 }, starvation_after: 10s }

identities:
  mops-session:
    cookies:  { JSESSIONID: "secret://mops/jsessionid" }
    headers:  { X-Token: "secret://mops/token" }
    user_agent: "Mozilla/5.0 ..."
    locale: zh-TW
    proxy_url: ""

defaults:
  methods: [GET]
  pacing:  { rate: 1/s, burst: 1, max_inflight: 2 }
  routing: { kind: auto, data_paths: [] }
  reader:  { respond_with: markdown, timeout: 30s }
  http:    { timeout: 30s, max_body: 32MB, max_request_body: 1MB, follow_redirects: 5 }
  retry:   { max_attempts: 3, backoff: exponential, base: 2s, max: 2m, on: [backend_unavailable] }
  session: { login_url: "" }

profiles:
  mops:
    match: [mops.twse.com.tw]
    methods: [GET, POST]
    pacing:  { rate: 2/s, burst: 2, max_inflight: 2, key: twse }
    routing: { kind: auto, data_paths: ["/api/**"] }
    reader:  { engine: curl, respond_timing: html, remove_selector: [nav, footer] }
    identity: mops-session
    retry:   { on: [backend_unavailable, target_unreachable, "429", "503"] }
    session: { login_url: "https://mops.twse.com.tw/login*" }
`

func mustParse(t *testing.T, src string) *Config {
	t.Helper()
	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return cfg
}

// wantErr asserts that src fails to load with an error containing every substring.
func wantErr(t *testing.T, src string, substrs ...string) {
	t.Helper()
	_, err := Parse([]byte(src))
	if err == nil {
		t.Fatalf("Parse succeeded, want error containing %q", substrs)
	}
	for _, s := range substrs {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q does not contain %q", err, s)
		}
	}
}

func TestPlanExampleYieldsExpectedMopsProfile(t *testing.T) {
	cfg := mustParse(t, planExample)
	p := cfg.Profiles["mops"]
	if p == nil {
		t.Fatal("profile mops missing")
	}
	want := BuiltinDefaults()
	want.Name = "mops"
	want.Match = []string{"mops.twse.com.tw"}
	want.Methods = []string{"GET", "POST"}
	want.Pacing = Pacing{Rate: 2, Burst: 2, MaxInflight: 2, Key: "twse"}
	want.Routing = Routing{Kind: RoutingAuto, DataPaths: []string{"/api/**"}}
	want.Reader.Engine = "curl"
	want.Reader.RespondTiming = "html"
	want.Reader.RemoveSelector = []string{"nav", "footer"}
	want.Identity = "mops-session"
	want.Retry.On = []string{"backend_unavailable", "target_unreachable", "429", "503"}
	want.Session.LoginURL = "https://mops.twse.com.tw/login*"
	if !reflect.DeepEqual(p, want) {
		t.Errorf("mops profile:\n got %+v\nwant %+v", p, want)
	}
	if p.Retry.MaxAttempts != 3 {
		t.Errorf("Retry.MaxAttempts = %d, want inherited 3", p.Retry.MaxAttempts)
	}
}

func TestPlanExampleDefaultsEqualBuiltinDefaults(t *testing.T) {
	cfg := mustParse(t, planExample)
	if !reflect.DeepEqual(cfg.Defaults, BuiltinDefaults()) {
		t.Errorf("Defaults:\n got %+v\nwant %+v", cfg.Defaults, BuiltinDefaults())
	}
	if !reflect.DeepEqual(cfg.Engine, BuiltinEngine()) {
		t.Errorf("Engine = %+v, want %+v", cfg.Engine, BuiltinEngine())
	}
	if cfg.Version != 1 {
		t.Errorf("Version = %d", cfg.Version)
	}
}

func TestIdentitiesKeepSecretReferencesUnresolved(t *testing.T) {
	cfg := mustParse(t, planExample)
	want := Identity{
		Cookies:   map[string]string{"JSESSIONID": "secret://mops/jsessionid"},
		Headers:   map[string]string{"X-Token": "secret://mops/token"},
		UserAgent: "Mozilla/5.0 ...",
		Locale:    "zh-TW",
	}
	if got := cfg.Identities["mops-session"]; !reflect.DeepEqual(got, want) {
		t.Errorf("identity = %+v, want %+v", got, want)
	}
}

func TestEmptyFileYieldsBuiltinDefaults(t *testing.T) {
	for _, src := range []string{"", "\n", "# only a comment\n"} {
		cfg := mustParse(t, src)
		if !reflect.DeepEqual(cfg.Defaults, BuiltinDefaults()) {
			t.Errorf("%q: Defaults = %+v", src, cfg.Defaults)
		}
		if !reflect.DeepEqual(cfg.Engine, BuiltinEngine()) {
			t.Errorf("%q: Engine = %+v", src, cfg.Engine)
		}
		if len(cfg.Profiles) != 0 || len(cfg.Identities) != 0 {
			t.Errorf("%q: profiles %v identities %v, want none", src, cfg.Profiles, cfg.Identities)
		}
	}
}

func TestNoDefaultsBlockYieldsBuiltinDefaults(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    match: [example.com]\n")
	if !reflect.DeepEqual(cfg.Defaults, BuiltinDefaults()) {
		t.Errorf("Defaults = %+v", cfg.Defaults)
	}
	want := BuiltinDefaults()
	want.Name, want.Match, want.Pacing.Key = "ex", []string{"example.com"}, "ex"
	if !reflect.DeepEqual(cfg.Profiles["ex"], want) {
		t.Errorf("ex = %+v, want %+v", cfg.Profiles["ex"], want)
	}
}

func TestDefaultsMergeOverBuiltinsFieldByField(t *testing.T) {
	cfg := mustParse(t, "version: 1\ndefaults:\n  pacing: { rate: 5/s }\n  http: { max_body: 1MB }\n")
	d := cfg.Defaults
	if d.Pacing.Rate != 5 || d.Pacing.Burst != 1 || d.Pacing.MaxInflight != 2 {
		t.Errorf("Pacing = %+v, want rate 5 with built-in burst 1 and max_inflight 2", d.Pacing)
	}
	if d.HTTP.MaxBody != 1<<20 || d.HTTP.Timeout != 30*time.Second || d.HTTP.UserAgent != ChromeUserAgent {
		t.Errorf("HTTP = %+v", d.HTTP)
	}
	if d.Name != DefaultName || d.Pacing.Key != "" {
		t.Errorf("Name %q Key %q, want %q and empty key", d.Name, d.Pacing.Key, DefaultName)
	}
}

func TestProfileInheritsFileDefaults(t *testing.T) {
	cfg := mustParse(t, "version: 1\ndefaults:\n  retry: { max_attempts: 7 }\n  reader: { remove_selector: [nav] }\nprofiles:\n  ex:\n    retry: { backoff: constant }\n")
	p := cfg.Profiles["ex"]
	if p.Retry.MaxAttempts != 7 || p.Retry.Backoff != BackoffConstant || p.Retry.Base != 2*time.Second {
		t.Errorf("Retry = %+v", p.Retry)
	}
	if !reflect.DeepEqual(p.Reader.RemoveSelector, []string{"nav"}) {
		t.Errorf("RemoveSelector = %v, want inherited [nav]", p.Reader.RemoveSelector)
	}
}

func TestProfileListsReplaceDefaultLists(t *testing.T) {
	cfg := mustParse(t, "version: 1\ndefaults:\n  reader: { remove_selector: [nav, footer] }\n  retry: { on: [backend_unavailable, target_timeout] }\nprofiles:\n  ex:\n    reader: { remove_selector: [aside] }\n    retry: { on: [\"503\"] }\n")
	p := cfg.Profiles["ex"]
	if !reflect.DeepEqual(p.Reader.RemoveSelector, []string{"aside"}) {
		t.Errorf("RemoveSelector = %v, want [aside]", p.Reader.RemoveSelector)
	}
	if !reflect.DeepEqual(p.Retry.On, []string{"503"}) {
		t.Errorf("Retry.On = %v, want [503]", p.Retry.On)
	}
}

func TestEmptyListReplacesDefaultList(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    retry: { on: [] }\n")
	if on := cfg.Profiles["ex"].Retry.On; on == nil || len(on) != 0 {
		t.Errorf("Retry.On = %#v, want empty", on)
	}
}

func TestProfilesDoNotShareListsWithDefaults(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  a: {}\n  b: {}\n")
	cfg.Profiles["a"].Retry.On[0] = "changed"
	if cfg.Profiles["b"].Retry.On[0] != "backend_unavailable" || cfg.Defaults.Retry.On[0] != "backend_unavailable" {
		t.Error("profiles share list storage")
	}
}

func TestPacingKeyDefaultsToProfileName(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    match: [example.com]\n")
	if got := cfg.Profiles["ex"].Pacing.Key; got != "ex" {
		t.Errorf("Pacing.Key = %q, want ex", got)
	}
}

func TestProfileNameIsMapKey(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  my-site: {}\n")
	if got := cfg.Profiles["my-site"].Name; got != "my-site" {
		t.Errorf("Name = %q", got)
	}
}

func TestEngineMergesOverBuiltinFieldByField(t *testing.T) {
	cfg := mustParse(t, "version: 1\nengine:\n  tls: { hello: firefox }\n  pools:\n    reader: { capacity: 4, starvation_after: 5s }\n")
	want := BuiltinEngine()
	want.TLS.Hello = HelloFirefox
	want.Pools.Reader.Capacity = 4
	want.Pools.Reader.StarvationAfter = 5 * time.Second
	if !reflect.DeepEqual(cfg.Engine, want) {
		t.Errorf("Engine = %+v, want %+v", cfg.Engine, want)
	}
}

func TestMethodsAreUppercased(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    methods: [get, Post]\n")
	if got := cfg.Profiles["ex"].Methods; !reflect.DeepEqual(got, []string{"GET", "POST"}) {
		t.Errorf("Methods = %v", got)
	}
}

func TestSelectorMayBeASingleString(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    reader: { target_selector: main, wait_for_selector: [\"#a\", \".b\"] }\n")
	r := cfg.Profiles["ex"].Reader
	if !reflect.DeepEqual(r.TargetSelector, []string{"main"}) || !reflect.DeepEqual(r.WaitForSelector, []string{"#a", ".b"}) {
		t.Errorf("selectors = %v / %v", r.TargetSelector, r.WaitForSelector)
	}
}

func TestReaderMarkdownStyleIsLoaded(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    reader:\n      markdown: { heading_style: atx, hr: \"---\", bullet_list_marker: \"-\", em_delimiter: _, strong_delimiter: \"**\", link_style: referenced, link_reference_style: full }\n")
	want := MarkdownStyle{HeadingStyle: "atx", HR: "---", BulletListMarker: "-", EmDelimiter: "_", StrongDelimiter: "**", LinkStyle: "referenced", LinkReferenceStyle: "full"}
	if got := cfg.Profiles["ex"].Reader.Markdown; got != want {
		t.Errorf("Markdown = %+v", got)
	}
}

func TestRatesConvertToTokensPerSecond(t *testing.T) {
	for in, want := range map[string]float64{"2/s": 2, "30/m": 0.5, "3600/h": 1, "0.5/s": 0.5} {
		got, err := parseRate(in)
		if err != nil || got != want {
			t.Errorf("parseRate(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestSizesUseBinaryMultiples(t *testing.T) {
	for in, want := range map[string]int64{"100B": 100, "512KB": 512 << 10, "1MB": 1 << 20, "32MB": 32 << 20, "2GB": 2 << 30, "100": 100} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
}

func TestDurationsAreParsed(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    retry: { base: 500ms, max: 1h }\n    reader: { timeout: 45s }\n")
	p := cfg.Profiles["ex"]
	if p.Retry.Base != 500*time.Millisecond || p.Retry.Max != time.Hour || p.Reader.Timeout != 45*time.Second {
		t.Errorf("durations = %v %v %v", p.Retry.Base, p.Retry.Max, p.Reader.Timeout)
	}
}

func TestMatchEntriesAreLowercased(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    match: [Example.COM., \"*.Sub.Example.com\"]\n")
	if got := cfg.Profiles["ex"].Match; !reflect.DeepEqual(got, []string{"example.com", "*.sub.example.com"}) {
		t.Errorf("Match = %v", got)
	}
}

func TestUnknownKeyFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  mops:\n    pacing: { rate: 1/s, speed: 3 }\n", "profiles.mops.pacing.speed", "unknown key")
}

func TestUnknownTopLevelKeyFails(t *testing.T) {
	wantErr(t, "version: 1\nhosts: {}\n", "hosts: unknown key")
}

func TestDuplicateKeyFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    methods: [GET]\n    methods: [POST]\n", "profiles.ex.methods", "duplicate key")
}

func TestWrongValueTypeFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    pacing: { burst: many }\n", "profiles.ex.pacing.burst", "integer")
}

func TestInvalidGlobFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    routing: { data_paths: [\"api/*\"] }\n", "profiles.ex.routing.data_paths[0]")
}

func TestInvalidDurationFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  http: { timeout: 30 }\n", "defaults.http.timeout", "invalid duration")
}

func TestNegativeDurationFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  retry: { base: -1s }\n", "defaults.retry.base")
}

func TestInvalidRateFails(t *testing.T) {
	for _, r := range []string{"2", "2/d", "x/s", "0/s", "-1/s"} {
		wantErr(t, "version: 1\nprofiles:\n  mops:\n    pacing: { rate: \""+r+"\" }\n", "profiles.mops.pacing.rate", "invalid rate")
	}
}

func TestInvalidSizeFails(t *testing.T) {
	for _, s := range []string{"32TB", "MB", "1.5MB", "-1MB", "lots"} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    http: { max_body: \""+s+"\" }\n", "profiles.ex.http.max_body", "invalid size")
	}
}

func TestUndefinedIdentityFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    identity: ghost\n", "profiles.ex.identity", "\"ghost\" is not defined")
}

func TestUndefinedIdentityInDefaultsFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  identity: ghost\n", "defaults.identity")
}

func TestDuplicateExactMatchFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  a:\n    match: [example.com]\n  b:\n    match: [www.example.com, Example.com]\n", "profiles.b.match[1]", "profile \"a\"")
}

func TestSharedPacingKeyWithDifferentLimitsFails(t *testing.T) {
	for field, pacing := range map[string]string{
		"rate":         "{ rate: 2/s, key: k }",
		"burst":        "{ burst: 5, key: k }",
		"max_inflight": "{ max_inflight: 9, key: k }",
	} {
		t.Run(field, func(t *testing.T) {
			wantErr(t, "version: 1\nprofiles:\n  a:\n    pacing: { key: k }\n  b:\n    pacing: "+pacing+"\n", "profiles.b.pacing", "\"k\"")
		})
	}
}

func TestSharedPacingKeyWithSameLimitsLoads(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  a:\n    pacing: { rate: 2/s, key: twse }\n  b:\n    pacing: { rate: 120/m, key: twse }\n")
	if cfg.Profiles["a"].Pacing.Key != "twse" || cfg.Profiles["b"].Pacing.Key != "twse" {
		t.Error("pacing keys not kept")
	}
}

func TestProfileNamedDefaultFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  default:\n    match: [example.com]\n", "profiles.default", "reserved")
}

func TestMatchStarFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  all:\n    match: [\"*\"]\n", "profiles.all.match[0]", "not allowed")
}

func TestMalformedMatchEntryFails(t *testing.T) {
	for _, m := range []string{"https://example.com", "example.com/path", "foo*.com", "*.", ""} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    match: [\""+m+"\"]\n", "profiles.ex.match[0]")
	}
}

func TestForbiddenMatchHostFails(t *testing.T) {
	for _, m := range []string{"localhost", "*.localhost", "foo.localhost", "reader", "10.0.0.1", "169.254.169.254", "[::1]", "*.foo.localhost"} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    match: [\""+m+"\"]\n", "profiles.ex.match[0]", "forbidden host")
	}
}

func TestPublicSuffixWildcardMatchIsAllowed(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    match: [\"*.com\", \"*.com.tw\", \"8.8.8.8\"]\n")
	if len(cfg.Profiles["ex"].Match) != 3 {
		t.Errorf("Match = %v", cfg.Profiles["ex"].Match)
	}
}

func TestInvalidRoutingKindFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    routing: { kind: page }\n", "profiles.ex.routing.kind")
}

func TestInvalidBackoffFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  retry: { backoff: linear }\n", "defaults.retry.backoff")
}

func TestInvalidTLSHelloFails(t *testing.T) {
	wantErr(t, "version: 1\nengine:\n  tls: { hello: safari }\n", "engine.tls.hello")
}

func TestInvalidRespondWithFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    reader: { respond_with: screenshot }\n", "profiles.ex.reader.respond_with")
}

func TestBrowserEngineWithHTMLOutputFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    reader: { engine: browser, respond_with: html }\n", "profiles.ex.reader", "browser", "html")
}

func TestBrowserEngineWithHTMLOutputFailsWhenSplitAcrossDefaultsAndProfile(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  reader: { respond_with: html }\nprofiles:\n  ex:\n    reader: { engine: browser }\n", "profiles.ex.reader")
	wantErr(t, "version: 1\ndefaults:\n  reader: { engine: browser, respond_with: html }\n", "defaults.reader")
}

func TestHTMLOutputWithUnpinnedOrCurlEngineLoads(t *testing.T) {
	for _, src := range []string{
		"version: 1\nprofiles:\n  ex:\n    reader: { respond_with: html }\n",
		"version: 1\nprofiles:\n  ex:\n    reader: { engine: curl, respond_with: html }\n",
		"version: 1\nprofiles:\n  ex:\n    reader: { engine: browser, respond_with: markdown }\n",
	} {
		if _, err := Parse([]byte(src)); err != nil {
			t.Errorf("Parse(%q) = %v, want nil", src, err)
		}
	}
}

func TestNonRetryableClassInRetryOnFails(t *testing.T) {
	for _, c := range []string{"canceled", "internal", "target_forbidden", "body_too_large", "reader_contract"} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    retry: { on: [backend_unavailable, "+c+"] }\n", "profiles.ex.retry.on[1]", "retrying it can't help")
	}
}

func TestUnknownRetryOnEntryFails(t *testing.T) {
	for _, c := range []string{"timeout", "99", "600", "4xx", "0429"} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    retry: { on: [\""+c+"\"] }\n", "profiles.ex.retry.on[0]", "not a retryable error class")
	}
}

func TestRetryOnAcceptsRetryableClassesAndStatusCodes(t *testing.T) {
	cfg := mustParse(t, "version: 1\nprofiles:\n  ex:\n    retry: { on: [backend_unavailable, target_unreachable, target_timeout, 100, \"429\", \"599\"] }\n")
	want := []string{"backend_unavailable", "target_unreachable", "target_timeout", "100", "429", "599"}
	if got := cfg.Profiles["ex"].Retry.On; !reflect.DeepEqual(got, want) {
		t.Errorf("Retry.On = %v", got)
	}
}

func TestForbiddenReaderOptionsAreNotAllowed(t *testing.T) {
	for _, k := range []string{"viewport", "inject_page_script", "inject_frame_script", "instruction", "json_schema", "with_generated_alt"} {
		wantErr(t, "version: 1\nprofiles:\n  ex:\n    reader:\n      "+k+": x\n", "profiles.ex.reader."+k, "not allowed")
	}
}

func TestForbiddenReaderOptionInDefaultsIsNotAllowed(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  reader: { viewport: { width: 1 } }\n", "defaults.reader.viewport", "not allowed")
}

func TestMatchInDefaultsFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  match: [example.com]\n", "defaults.match")
}

func TestPacingKeyInDefaultsFails(t *testing.T) {
	wantErr(t, "version: 1\ndefaults:\n  pacing: { key: shared }\n", "defaults.pacing.key")
}

func TestVersionMustBeOne(t *testing.T) {
	wantErr(t, "version: 2\n", "version")
}

func TestMissingVersionFails(t *testing.T) {
	wantErr(t, "profiles: {}\n", "version: missing")
}

func TestNonPositiveLimitFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles:\n  ex:\n    pacing: { burst: 0 }\n", "profiles.ex.pacing.burst")
}

func TestErrorsNeverContainSecretValues(t *testing.T) {
	const secret = "s3cr3t-value"
	for _, src := range []string{
		"version: 1\nidentities:\n  id:\n    cookies: { A: { nested: " + secret + " } }\n",
		"version: 1\nidentities:\n  id:\n    headers: [" + secret + "]\n",
		"version: 1\nidentities:\n  id:\n    proxy_url: " + secret + "\n    extra: " + secret + "\n",
		"version: 1\nidentities:\n  id:\n    cookies: { A: " + secret + " }\nprofiles:\n  ex: { identity: other }\n",
	} {
		_, err := Parse([]byte(src))
		if err == nil {
			t.Fatalf("Parse(%q) succeeded, want error", src)
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaks the secret: %v", err)
		}
	}
}

func TestInvalidYAMLFails(t *testing.T) {
	wantErr(t, "version: 1\nprofiles: [\n", "invalid YAML")
}

func TestLoadReadsTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	if err := os.WriteFile(path, []byte(planExample), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Profiles["mops"] == nil {
		t.Error("profile mops missing")
	}
}

func TestLoadErrorNamesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.yaml")
	if err := os.WriteFile(path, []byte("version: 3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), path) {
		t.Errorf("Load error = %v, want it to name %s", err, path)
	}
}

func TestLoadMissingFileFails(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.yaml")); err == nil {
		t.Error("Load of a missing file succeeded")
	}
}
