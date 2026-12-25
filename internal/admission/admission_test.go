package admission

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

// newProfile returns a fully merged file profile: built-in defaults plus the given name,
// match list and pacing key.
func newProfile(name, key string, match ...string) *profile.Profile {
	p := profile.BuiltinDefaults()
	p.Name = name
	p.Match = match
	p.Pacing.Key = key
	return p
}

func newAdmission(profiles ...*profile.Profile) *Admission {
	cfg := &profile.Config{
		Version:  1,
		Engine:   profile.BuiltinEngine(),
		Defaults: profile.BuiltinDefaults(),
		Profiles: map[string]*profile.Profile{},
	}
	for _, p := range profiles {
		cfg.Profiles[p.Name] = p
	}
	return New(cfg)
}

func mustBuild(t *testing.T, a *Admission, req FetchRequest) executor.Task {
	t.Helper()
	task, err := a.Build(req)
	if err != nil {
		t.Fatalf("Build(%+v) = %v", req, err)
	}
	return task
}

func wantError(t *testing.T, err error, code error, field string) {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want *Error", err, err)
	}
	if !errors.Is(err, code) || e.Field != field {
		t.Fatalf("err = {Code: %v, Field: %q}, want {Code: %v, Field: %q}", e.Code, e.Field, code, field)
	}
}

func TestURLIsNormalized(t *testing.T) {
	a := newAdmission()
	for _, tc := range []struct{ in, want string }{
		{"HTTPS://Example.COM/Path?B=2&a=1", "https://example.com/Path?B=2&a=1"},
		{"https://example.com./x", "https://example.com/x"},
		{"https://example.com:443/x", "https://example.com/x"},
		{"http://example.com:80/x", "http://example.com/x"},
		{"https://example.com:8443/x", "https://example.com:8443/x"},
		{"http://example.com:443/x", "http://example.com:443/x"},
		{"https://example.com/x?q=1#frag", "https://example.com/x?q=1"},
		{"https://example.com/a%2Fb/C?x=%41", "https://example.com/a%2Fb/C?x=%41"},
		{"https://example.com", "https://example.com"},
		{"https://[2606:4700::1111]:443/", "https://[2606:4700::1111]/"},
		{"https://[2606:4700::1111]:8443/", "https://[2606:4700::1111]:8443/"},
	} {
		if got := mustBuild(t, a, FetchRequest{URL: tc.in}).URL; got != tc.want {
			t.Errorf("URL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestInvalidURLIsInvalidRequest(t *testing.T) {
	a := newAdmission()
	for _, in := range []string{
		"ftp://example.com/x",
		"file:///etc/passwd",
		"example.com/x",
		"https:///x",
		"https://",
		"http:example.com",
		"https://exa mple.com/",
		"",
	} {
		_, err := a.Build(FetchRequest{URL: in})
		wantError(t, err, ErrInvalidRequest, "url")
	}
}

func TestMethodIsUppercasedAndEmptyMeansGet(t *testing.T) {
	p := newProfile("api", "api", "api.example.com")
	p.Methods = []string{"GET", "POST"}
	a := newAdmission(p)
	for _, tc := range []struct{ in, want string }{{"", "GET"}, {"get", "GET"}, {"post", "POST"}} {
		task := mustBuild(t, a, FetchRequest{URL: "https://api.example.com/x", Method: tc.in})
		if task.Method != tc.want {
			t.Errorf("Method(%q) = %q, want %q", tc.in, task.Method, tc.want)
		}
	}
}

func TestExplicitProfileIsUsed(t *testing.T) {
	named := newProfile("named", "named", "other.example.org")
	byHost := newProfile("host", "host", "example.com")
	a := newAdmission(named, byHost)
	task := mustBuild(t, a, FetchRequest{URL: "https://example.com/", Profile: "named"})
	if task.Profile != named {
		t.Errorf("Profile = %q, want named", task.Profile.Name)
	}
}

func TestUnknownProfileIsInvalidRequest(t *testing.T) {
	a := newAdmission(newProfile("known", "known", "example.com"))
	_, err := a.Build(FetchRequest{URL: "https://example.com/", Profile: "missing"})
	wantError(t, err, ErrInvalidRequest, "profile")
}

func TestMostSpecificProfileMatchWins(t *testing.T) {
	exact := newProfile("exact", "exact", "a.b.example.com")
	long := newProfile("long", "long", "*.b.example.com")
	short := newProfile("short", "short", "*.example.com")
	a := newAdmission(exact, long, short)
	for _, tc := range []struct{ host, want string }{
		{"a.b.example.com", "exact"},
		{"A.B.Example.com.", "exact"},
		{"c.b.example.com", "long"},
		{"x.y.b.example.com", "long"},
		{"b.example.com", "short"},
		{"z.example.com", "short"},
		{"example.com", profile.DefaultName},
		{"notexample.com", profile.DefaultName},
	} {
		task := mustBuild(t, a, FetchRequest{URL: "https://" + tc.host + "/"})
		if task.Profile.Name != tc.want {
			t.Errorf("profile for %s = %q, want %q", tc.host, task.Profile.Name, tc.want)
		}
	}
}

func TestUnmatchedHostUsesDefaults(t *testing.T) {
	a := newAdmission(newProfile("p", "p", "example.com"))
	task := mustBuild(t, a, FetchRequest{URL: "https://unrelated.org/"})
	if task.Profile != a.cfg.Defaults {
		t.Errorf("Profile = %q, want the defaults", task.Profile.Name)
	}
}

func TestForbiddenHostIsRefused(t *testing.T) {
	a := newAdmission()
	for _, in := range []string{
		"http://127.0.0.1/",
		"http://10.0.0.1:8080/",
		"http://169.254.169.254/latest/meta-data",
		"http://[::1]/",
		"http://[::ffff:10.0.0.1]/",
		"http://localhost/",
		"http://LOCALHOST./",
		"http://api.localhost/",
		"http://reader:3000/",
		"http://minio/",
	} {
		_, err := a.Build(FetchRequest{URL: in})
		wantError(t, err, ErrHostForbidden, "url")
	}
}

func TestMethodNotInProfileIsInvalidRequest(t *testing.T) {
	a := newAdmission()
	_, err := a.Build(FetchRequest{URL: "https://example.com/x", Method: "POST"})
	wantError(t, err, ErrInvalidRequest, "method")
}

func TestBodyOverLimitIsInvalidRequest(t *testing.T) {
	p := newProfile("api", "api", "api.example.com")
	p.Methods = []string{"GET", "POST"}
	p.HTTP.MaxRequestBody = 4
	a := newAdmission(p)
	if _, err := a.Build(FetchRequest{URL: "https://api.example.com/x", Method: "POST", Body: []byte("1234")}); err != nil {
		t.Fatalf("body at the limit: %v", err)
	}
	_, err := a.Build(FetchRequest{URL: "https://api.example.com/x", Method: "POST", Body: []byte("12345")})
	wantError(t, err, ErrInvalidRequest, "body")
}

func TestRoutingFirstMatchingRuleWins(t *testing.T) {
	data := newProfile("data", "data", "api.example.com")
	data.Routing.Kind = profile.RoutingData
	paths := newProfile("paths", "paths", "paths.example.com")
	paths.Routing.DataPaths = []string{"/api/**", "/v1/*/quote"}
	post := newProfile("post", "post", "post.example.com")
	post.Methods = []string{"GET", "POST", "DELETE"}
	a := newAdmission(data, paths, post)
	for _, tc := range []struct {
		name, method, url string
		want              executor.BackendKind
	}{
		{"non-GET goes to http", "POST", "https://post.example.com/page", executor.BackendHTTP},
		{"DELETE goes to http", "DELETE", "https://post.example.com/page", executor.BackendHTTP},
		{"json extension goes to http", "GET", "https://example.com/a/b.json", executor.BackendHTTP},
		{"csv extension is case-insensitive", "GET", "https://example.com/a/B.CSV", executor.BackendHTTP},
		{"query is ignored for extension", "GET", "https://example.com/a.json?x=1", executor.BackendHTTP},
		{"extension in query does not count", "GET", "https://example.com/a?f=x.json", executor.BackendReader},
		{"extension only on last segment", "GET", "https://example.com/x.json/page", executor.BackendReader},
		{"routing kind data goes to http", "GET", "https://api.example.com/quote?id=1", executor.BackendHTTP},
		{"data_paths ** match goes to http", "GET", "https://paths.example.com/api/v2/quote?id=1", executor.BackendHTTP},
		{"data_paths * match goes to http", "GET", "https://paths.example.com/v1/tw/quote", executor.BackendHTTP},
		{"data_paths miss goes to reader", "GET", "https://paths.example.com/v1/tw/x/quote", executor.BackendReader},
		{"page goes to reader", "GET", "https://example.com/article", executor.BackendReader},
		{"pdf goes to reader", "GET", "https://example.com/doc.pdf", executor.BackendReader},
		{"root goes to reader", "GET", "https://example.com", executor.BackendReader},
	} {
		task := mustBuild(t, a, FetchRequest{URL: tc.url, Method: tc.method})
		if task.Backend != tc.want {
			t.Errorf("%s: Backend = %q, want %q", tc.name, task.Backend, tc.want)
		}
	}
}

func TestReaderRouteRefusesHeadersAndBody(t *testing.T) {
	a := newAdmission()
	_, err := a.Build(FetchRequest{URL: "https://example.com/page", Header: http.Header{"X-A": {"1"}}})
	wantError(t, err, ErrInvalidRequest, "headers")
	_, err = a.Build(FetchRequest{URL: "https://example.com/page", Body: []byte("x")})
	wantError(t, err, ErrInvalidRequest, "body")
}

func TestHTTPRoutePassesHeadersAndBodyThrough(t *testing.T) {
	p := newProfile("api", "api", "api.example.com")
	p.Methods = []string{"GET", "POST"}
	a := newAdmission(p)
	h := http.Header{"X-A": {"1"}}
	task := mustBuild(t, a, FetchRequest{URL: "https://api.example.com/x", Method: "POST", Header: h, Body: []byte("{}")})
	if task.Header.Get("X-A") != "1" || string(task.Body) != "{}" {
		t.Errorf("Header/Body = %v/%q, want passed through", task.Header, task.Body)
	}
}

func TestCostClassFollowsBackendAndPinnedReaderOptions(t *testing.T) {
	mk := func(name, engine, timing string) *profile.Profile {
		p := newProfile(name, name, name+".example.com")
		p.Reader.Engine = engine
		p.Reader.RespondTiming = timing
		return p
	}
	a := newAdmission(
		mk("curl", "curl", ""),
		mk("html", "", "html"),
		mk("visible", "browser", "visible-content"),
		mk("browser", "browser", ""),
		mk("idle", "", "network-idle"),
	)
	for _, tc := range []struct {
		url  string
		want executor.CostClass
	}{
		{"https://example.com/a.json", executor.CostHTTP},
		{"https://curl.example.com/", executor.CostLight},
		{"https://html.example.com/", executor.CostLight},
		{"https://visible.example.com/", executor.CostLight},
		{"https://browser.example.com/", executor.CostHeavy},
		{"https://idle.example.com/", executor.CostHeavy},
		{"https://example.com/", executor.CostHeavy},
	} {
		if got := mustBuild(t, a, FetchRequest{URL: tc.url}).Cost; got != tc.want {
			t.Errorf("Cost(%s) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestPacingKeyOfMatchedProfile(t *testing.T) {
	keyed := newProfile("mops", "twse", "mops.twse.com.tw")
	unkeyed := newProfile("plain", "", "plain.example.com")
	a := newAdmission(keyed, unkeyed)
	if got := mustBuild(t, a, FetchRequest{URL: "https://mops.twse.com.tw/"}).PacingKey; got != "twse" {
		t.Errorf("PacingKey = %q, want twse", got)
	}
	if got := mustBuild(t, a, FetchRequest{URL: "https://plain.example.com/"}).PacingKey; got != "plain" {
		t.Errorf("PacingKey = %q, want plain (the profile name)", got)
	}
	if got := mustBuild(t, a, FetchRequest{URL: "https://other.org/", Profile: "mops"}).PacingKey; got != "twse" {
		t.Errorf("PacingKey with explicit profile = %q, want twse", got)
	}
}

func TestPacingKeyOfDefaults(t *testing.T) {
	a := newAdmission()
	for _, tc := range []struct{ url, want string }{
		{"https://www.example.com/", "site:example.com"},
		{"https://a.b.example.co.uk/", "site:example.co.uk"},
		{"https://example.com/", "site:example.com"},
		{"https://co.uk/", "site:co.uk"},
		{"https://8.8.8.8/", "site:8.8.8.8"},
		{"https://[2606:4700::1111]/", "site:2606:4700::1111"},
	} {
		if got := mustBuild(t, a, FetchRequest{URL: tc.url}).PacingKey; got != tc.want {
			t.Errorf("PacingKey(%s) = %q, want %q", tc.url, got, tc.want)
		}
	}
}

func TestTaskCarriesRequestFields(t *testing.T) {
	a := newAdmission()
	task := mustBuild(t, a, FetchRequest{RequestID: "01JREQ", URL: "https://Example.com/x#f"})
	if task.RequestID != "01JREQ" || task.Attempt != 1 || task.URL != "https://example.com/x" || task.Profile == nil {
		t.Errorf("Task = %+v", task)
	}
}

func TestChecksRunInPlanOrder(t *testing.T) {
	a := newAdmission()
	for _, tc := range []struct {
		name  string
		req   FetchRequest
		code  error
		field string
	}{
		{"url before profile", FetchRequest{URL: "ftp://x", Profile: "missing"}, ErrInvalidRequest, "url"},
		{"profile before forbidden host", FetchRequest{URL: "http://localhost/", Profile: "missing"}, ErrInvalidRequest, "profile"},
		{"forbidden host before method", FetchRequest{URL: "http://10.0.0.1/", Method: "POST"}, ErrHostForbidden, "url"},
		{"method before body limit", FetchRequest{URL: "https://example.com/", Method: "POST", Body: []byte(strings.Repeat("x", 2<<20))}, ErrInvalidRequest, "method"},
		{"headers before body on reader route", FetchRequest{URL: "https://example.com/", Header: http.Header{"A": {"1"}}, Body: []byte("x")}, ErrInvalidRequest, "headers"},
	} {
		_, err := a.Build(tc.req)
		var e *Error
		if !errors.As(err, &e) || !errors.Is(err, tc.code) || e.Field != tc.field {
			t.Errorf("%s: err = %v, want %v on %q", tc.name, err, tc.code, tc.field)
		}
	}
}
