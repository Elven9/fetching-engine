package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
)

const targetURL = "https://example.com/page"

// recorded serves a fixed Reader answer.
func recorded(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func defaultRequest() executor.Request {
	opts := profile.BuiltinDefaults().Reader
	return executor.Request{URL: targetURL, Method: http.MethodGet, Reader: &opts}
}

func fetch(t *testing.T, srv *httptest.Server, req executor.Request) (executor.Response, *executor.Error) {
	t.Helper()
	resp, err := New(srv.URL, srv.Client(), nil).Fetch(context.Background(), req)
	return resp, asExecError(t, err)
}

func asExecError(t *testing.T, err error) *executor.Error {
	t.Helper()
	if err == nil {
		return nil
	}
	var xe *executor.Error
	if !errors.As(err, &xe) {
		t.Fatalf("error is %T, want *executor.Error: %v", err, err)
	}
	return xe
}

func okEnvelope(data map[string]any) string {
	b, _ := json.Marshal(map[string]any{"code": 200, "status": 20000, "data": data})
	return string(b)
}

func TestKindIsReader(t *testing.T) {
	if got := New("http://reader", nil, nil).Kind(); got != executor.BackendReader {
		t.Fatalf("Kind() = %q, want %q", got, executor.BackendReader)
	}
}

func TestRequestShape(t *testing.T) {
	var gotMethod, gotPath string
	var gotHeader http.Header
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotHeader = r.Method, r.URL.Path, r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &gotBody); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		_, _ = io.WriteString(w, okEnvelope(map[string]any{"url": targetURL, "content": "x"}))
	}))
	defer srv.Close()

	req := executor.Request{
		URL: targetURL,
		Identity: executor.ResolvedIdentity{
			Name:      "mops",
			Cookies:   []*http.Cookie{{Name: "JSESSIONID", Value: "ABCD"}, {Name: "lang", Value: "zh"}},
			Headers:   http.Header{"Authorization": {"Bearer t"}, "X-Multi": {"a", "b"}},
			UserAgent: "UA/1",
			Locale:    "zh-TW",
			ProxyURL:  "http://proxy:8080",
		},
		Reader: &profile.ReaderOptions{
			Engine:          "browser",
			RespondTiming:   "network-idle",
			RespondWith:     "html",
			TargetSelector:  []string{"main"},
			RemoveSelector:  []string{"nav", "footer"},
			WaitForSelector: []string{"#ready"},
			Markdown: profile.MarkdownStyle{
				HeadingStyle: "atx", HR: "---", BulletListMarker: "-", EmDelimiter: "_",
				StrongDelimiter: "**", LinkStyle: "referenced", LinkReferenceStyle: "full",
			},
			Timeout: 2500 * time.Millisecond,
		},
	}
	if _, err := New(srv.URL+"/", srv.Client(), nil).Fetch(context.Background(), req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if gotMethod != http.MethodPost || gotPath != "/" {
		t.Errorf("request = %s %s, want POST /", gotMethod, gotPath)
	}
	for k, want := range map[string]string{
		"Content-Type": "application/json",
		"Accept":       "application/json",
		"X-No-Cache":   "true",
		"X-Set-Cookie": "JSESSIONID=ABCD, lang=zh",
	} {
		if got := gotHeader.Get(k); got != want {
			t.Errorf("header %s = %q, want %q", k, got, want)
		}
	}
	want := map[string]any{
		"url":             targetURL,
		"base":            "final",
		"customHeader":    map[string]any{"Authorization": "Bearer t", "X-Multi": "a, b"},
		"userAgent":       "UA/1",
		"locale":          "zh-TW",
		"proxyUrl":        "http://proxy:8080",
		"engine":          "browser",
		"respondTiming":   "network-idle",
		"respondWith":     "html",
		"targetSelector":  []any{"main"},
		"removeSelector":  []any{"nav", "footer"},
		"waitForSelector": []any{"#ready"},
		"markdown": map[string]any{
			"headingStyle": "atx", "hr": "---", "bulletListMarker": "-", "emDelimiter": "_",
			"strongDelimiter": "**", "linkStyle": "referenced", "linkReferenceStyle": "full",
		},
		"timeout": float64(3),
	}
	if !reflect.DeepEqual(gotBody, want) {
		t.Errorf("request body =\n%v\nwant\n%v", gotBody, want)
	}
}

func TestRequestOmitsEmptyOptionalFields(t *testing.T) {
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, okEnvelope(map[string]any{"url": targetURL, "content": "x"}))
	}))
	defer srv.Close()

	req := executor.Request{URL: targetURL, Reader: &profile.ReaderOptions{Timeout: 30 * time.Second}}
	if _, err := New(srv.URL, srv.Client(), nil).Fetch(context.Background(), req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	want := map[string]any{"url": targetURL, "base": "final", "timeout": float64(30)}
	if !reflect.DeepEqual(gotBody, want) {
		t.Errorf("request body = %v, want %v", gotBody, want)
	}
}

func TestOKWithoutTargetStatusLineIsTargetOKZero(t *testing.T) {
	srv := recorded(t, 200, okEnvelope(map[string]any{
		"title": "Example", "url": "https://example.com/final", "content": "# Example",
	}))
	resp, err := fetch(t, srv, defaultRequest())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	want := executor.Response{
		Target:      executor.TargetStatus{Class: executor.TargetOK, Code: 0},
		FinalURL:    "https://example.com/final",
		ContentType: "text/markdown; charset=utf-8",
		Body:        []byte("# Example"),
	}
	if !reflect.DeepEqual(resp, want) {
		t.Errorf("response = %+v, want %+v", resp, want)
	}
}

func TestEmptyContentIsOKWithEmptyBody(t *testing.T) {
	srv := recorded(t, 200, okEnvelope(map[string]any{
		"url": targetURL, "content": "", "warning": "This page maybe not yet fully loaded, consider explicitly specify a timeout.",
	}))
	resp, err := fetch(t, srv, defaultRequest())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if resp.Target != (executor.TargetStatus{Class: executor.TargetOK}) || len(resp.Body) != 0 {
		t.Errorf("response = %+v, want Target{ok,0} and empty body", resp)
	}
}

func TestTargetStatusLineGivesTargetStatusAndKeepsBody(t *testing.T) {
	cases := []struct {
		warning string
		want    executor.TargetStatus
	}{
		{"Target URL returned error 404: Not Found", executor.TargetStatus{Class: executor.TargetClientError, Code: 404}},
		{"Target URL returned error 500: Internal Server Error", executor.TargetStatus{Class: executor.TargetServerError, Code: 500}},
		{"This page maybe not yet fully loaded\nTarget URL returned error 403: Forbidden", executor.TargetStatus{Class: executor.TargetClientError, Code: 403}},
	}
	for _, tc := range cases {
		t.Run(tc.warning, func(t *testing.T) {
			srv := recorded(t, 200, okEnvelope(map[string]any{
				"url": targetURL, "content": "HTTP ERROR", "warning": tc.warning,
			}))
			resp, err := fetch(t, srv, defaultRequest())
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if resp.Target != tc.want {
				t.Errorf("Target = %+v, want %+v", resp.Target, tc.want)
			}
			if string(resp.Body) != "HTTP ERROR" {
				t.Errorf("Body = %q, want the error page kept", resp.Body)
			}
		})
	}
}

func TestAdvisoryWarningsAreLoggedNotReturned(t *testing.T) {
	srv := recorded(t, 200, okEnvelope(map[string]any{
		"url": targetURL, "content": "c",
		"warning": "This page contains hidden iframe\nTarget URL returned error 404: Not Found\nThis page contains shadow DOM",
	}))
	var logs bytes.Buffer
	b := New(srv.URL, srv.Client(), slog.New(slog.NewTextHandler(&logs, nil)))

	resp, err := b.Fetch(context.Background(), defaultRequest())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if resp.Target.Code != 404 || string(resp.Body) != "c" {
		t.Errorf("response = %+v, want target 404 and body unchanged", resp)
	}
	out := logs.String()
	for _, w := range []string{"hidden iframe", "shadow DOM"} {
		if !strings.Contains(out, w) {
			t.Errorf("log %q does not contain advisory %q", out, w)
		}
	}
	if strings.Contains(out, "returned error") {
		t.Errorf("target-status line was logged as advisory: %q", out)
	}
}

func TestAdvisoryWarningLogsRequestIDAndRedactedTarget(t *testing.T) {
	srv := recorded(t, 200, okEnvelope(map[string]any{"url": targetURL, "content": "c", "warning": "This page contains hidden iframe"}))
	var logs bytes.Buffer
	b := New(srv.URL, srv.Client(), slog.New(slog.NewJSONHandler(&logs, nil)))
	req := defaultRequest()
	req.RequestID = "01JH0000000000000000000000"
	req.URL = "https://user:pw@Example.com/page?token=s3cret#frag"

	if _, err := b.Fetch(context.Background(), req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	var line map[string]any
	if err := json.Unmarshal(logs.Bytes(), &line); err != nil {
		t.Fatalf("log is not one JSON line: %v: %s", err, logs.String())
	}
	want := map[string]any{
		"msg": "reader advisory warning", "request_id": req.RequestID,
		"host": "example.com", "path": "/page", "warning": "This page contains hidden iframe",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %v, want %v", k, line[k], v)
		}
	}
	for _, secret := range []string{"token", "s3cret", "frag", "pw", "url"} {
		if strings.Contains(logs.String(), secret) {
			t.Errorf("log line contains %q: %s", secret, logs.String())
		}
	}
}

func TestContentTypeFollowsRespondWith(t *testing.T) {
	cases := map[string]string{
		"":         "text/markdown; charset=utf-8",
		"markdown": "text/markdown; charset=utf-8",
		"html":     "text/html; charset=utf-8",
		"text":     "text/plain; charset=utf-8",
	}
	srv := recorded(t, 200, okEnvelope(map[string]any{"url": targetURL, "content": "c"}))
	for respondWith, want := range cases {
		t.Run(respondWith, func(t *testing.T) {
			req := executor.Request{URL: targetURL, Reader: &profile.ReaderOptions{RespondWith: respondWith, Timeout: time.Second}}
			resp, err := fetch(t, srv, req)
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if resp.ContentType != want {
				t.Errorf("ContentType = %q, want %q", resp.ContentType, want)
			}
		})
	}
}

func TestBodyComesFromTheDataFieldNamedByRespondWith(t *testing.T) {
	srv := recorded(t, 200, okEnvelope(map[string]any{
		"url": targetURL, "content": "the markdown", "html": "<p>the html</p>", "text": "the text",
	}))
	for respondWith, want := range map[string]string{
		"":         "the markdown",
		"markdown": "the markdown",
		"html":     "<p>the html</p>",
		"text":     "the text",
	} {
		t.Run(respondWith, func(t *testing.T) {
			req := executor.Request{URL: targetURL, Reader: &profile.ReaderOptions{RespondWith: respondWith, Timeout: time.Second}}
			resp, err := fetch(t, srv, req)
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if string(resp.Body) != want {
				t.Errorf("Body = %q, want %q", resp.Body, want)
			}
		})
	}
}

func TestCookieValuesArePercentEscapedForReader(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("x-set-cookie")
		_, _ = io.WriteString(w, okEnvelope(map[string]any{"url": targetURL, "content": "c"}))
	}))
	defer srv.Close()
	req := defaultRequest()
	req.Identity.Cookies = []*http.Cookie{{Name: "a", Value: "x%41y=="}}
	if _, err := fetch(t, srv, req); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got != "a=x%2541y==" {
		t.Errorf("x-set-cookie = %q, want %q", got, "a=x%2541y==")
	}
}

func TestNoCookieHeaderWithoutIdentityCookies(t *testing.T) {
	present := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, present = r.Header["X-Set-Cookie"]
		_, _ = io.WriteString(w, okEnvelope(map[string]any{"url": targetURL, "content": "c"}))
	}))
	defer srv.Close()
	if _, err := fetch(t, srv, defaultRequest()); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if present {
		t.Error("x-set-cookie sent without identity cookies")
	}
}

func TestRetryAfterIsAlwaysZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		_, _ = io.WriteString(w, okEnvelope(map[string]any{"url": targetURL, "content": "c"}))
	}))
	defer srv.Close()
	resp, err := fetch(t, srv, defaultRequest())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if resp.RetryAfter != 0 {
		t.Errorf("RetryAfter = %v, want 0", resp.RetryAfter)
	}
}

func TestMalformed200IsReaderContract(t *testing.T) {
	cases := map[string]string{
		"not JSON":        "<html>oops</html>",
		"no data":         `{"code":200,"status":20000}`,
		"data null":       `{"code":200,"status":20000,"data":null}`,
		"data not object": `{"code":200,"status":20000,"data":"text"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := fetch(t, recorded(t, 200, body), defaultRequest())
			if err == nil || err.Class != executor.ClassReaderContract {
				t.Errorf("err = %v, want reader_contract", err)
			}
		})
	}
}

func TestReaderErrorsMapToClasses(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		errName string
		message string
		want    executor.Class
	}{
		{"unresolvable domain", 400, "ParamValidationError", "Domain 'no-such-host.invalid' could not be resolved", executor.ClassTargetUnreachable},
		{"browser timeout", 422, "AssertionFailureError", "Failed to goto https://x: TimeoutError: Navigation timeout of 3000 ms exceeded", executor.ClassTargetTimeout},
		{"curl timeout", 422, "AssertionFailureError", "Failed to access https://x: Timeout was reached", executor.ClassTargetTimeout},
		{"file too large", 422, "AssertionFailureError", "Failed to access https://x: file too large", executor.ClassBodyTooLarge},
		{"empty file", 422, "AssertionFailureError", "Unexpected empty file", executor.ClassTargetUnreachable},
		{"net error", 422, "AssertionFailureError", "Failed to goto https://x: net::ERR_CONNECTION_REFUSED", executor.ClassTargetUnreachable},
		{"private destination", 451, "SecurityCompromiseError", "Request to localhost or non-public IP is not allowed", executor.ClassTargetForbidden},
		{"resource drain", 503, "ServiceNodeResourceDrainError", "Service node is draining", executor.ClassBackendUnavailable},
		{"resource drain any code", 429, "ServiceNodeResourceDrainError", "draining", executor.ClassBackendUnavailable},
		{"any 5xx", 500, "InternalServerError", "boom", executor.ClassBackendUnavailable},
		{"unknown name", 400, "SomethingNewError", "huh", executor.ClassReaderContract},
		{"unknown code", 404, "NotFoundError", "huh", executor.ClassReaderContract},
		{"422 other name", 422, "OtherError", "TimeoutError", executor.ClassReaderContract},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(map[string]any{"code": tc.status, "status": tc.status * 100, "name": tc.errName, "message": tc.message})
			_, err := fetch(t, recorded(t, tc.status, string(body)), defaultRequest())
			if err == nil || err.Class != tc.want {
				t.Errorf("err = %v, want class %s", err, tc.want)
			}
		})
	}
}

func TestNonJSONErrorBodyIsReaderContractBelow500(t *testing.T) {
	_, err := fetch(t, recorded(t, 418, "teapot"), defaultRequest())
	if err == nil || err.Class != executor.ClassReaderContract {
		t.Errorf("err = %v, want reader_contract", err)
	}
}

func TestNonJSON5xxIsBackendUnavailable(t *testing.T) {
	_, err := fetch(t, recorded(t, 502, "<html>Bad Gateway</html>"), defaultRequest())
	if err == nil || err.Class != executor.ClassBackendUnavailable {
		t.Errorf("err = %v, want backend_unavailable", err)
	}
}

func TestUnreachableReaderIsBackendUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	_, err := New(addr, nil, nil).Fetch(context.Background(), defaultRequest())
	if xe := asExecError(t, err); xe == nil || xe.Class != executor.ClassBackendUnavailable {
		t.Errorf("err = %v, want backend_unavailable", err)
	}
}

// slowReader answers only after the client gives up.
func slowReader(t *testing.T) *httptest.Server {
	t.Helper()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close
	return srv
}

func TestOwnDeadlineExpiredIsTargetTimeout(t *testing.T) {
	old := deadlineMargin
	deadlineMargin = 50 * time.Millisecond
	t.Cleanup(func() { deadlineMargin = old })

	srv := slowReader(t)
	req := executor.Request{URL: targetURL, Reader: &profile.ReaderOptions{Timeout: 50 * time.Millisecond}}
	start := time.Now()
	_, err := New(srv.URL, srv.Client(), nil).Fetch(context.Background(), req)
	if xe := asExecError(t, err); xe == nil || xe.Class != executor.ClassTargetTimeout {
		t.Errorf("err = %v, want target_timeout", err)
	}
	if d := time.Since(start); d < 100*time.Millisecond || d > 5*time.Second {
		t.Errorf("Fetch took %v, want about timeout + margin (100ms)", d)
	}
}

func TestCallerCancelIsCanceled(t *testing.T) {
	srv := slowReader(t)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	_, err := New(srv.URL, srv.Client(), nil).Fetch(ctx, defaultRequest())
	if xe := asExecError(t, err); xe == nil || xe.Class != executor.ClassCanceled {
		t.Errorf("err = %v, want canceled", err)
	}
}
