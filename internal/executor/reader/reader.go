// Package reader is the executor backend that fetches documents through a self-hosted Jina
// Reader (executor.md, "Backend: Reader Adapter"). It maps Reader's JSON envelope onto the
// executor's facts: a target status parsed from data.warning, or an *executor.Error class.
package reader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Elven9/fetch-engine/internal/executor"
	"github.com/Elven9/fetch-engine/internal/profile"
	"github.com/Elven9/fetch-engine/internal/redact"
)

// deadlineMargin is added to the profile's Reader timeout to get our own deadline. Reader can
// overrun its timeout by a few seconds; the margin lets Reader report the target timeout itself.
// A var so tests can shrink it.
var deadlineMargin = 15 * time.Second

// Content types by respondWith.
const (
	typeMarkdown = "text/markdown; charset=utf-8"
	typeHTML     = "text/html; charset=utf-8"
	typeText     = "text/plain; charset=utf-8"
)

// targetStatusLine matches the data.warning line that carries the target's status.
var targetStatusLine = regexp.MustCompile(`^Target URL returned error (\d{3})`)

// Backend is the Reader adapter. It implements executor.Backend.
type Backend struct {
	baseURL string
	client  *http.Client
	log     *slog.Logger
}

var _ executor.Backend = (*Backend)(nil)

// New returns a Reader adapter that posts to baseURL. A nil client gets a plain net/http
// client without a global timeout; deadlines come from the request context. A nil log
// discards the adapter's log lines.
func New(baseURL string, client *http.Client, log *slog.Logger) *Backend {
	if client == nil {
		client = &http.Client{}
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Backend{
		baseURL: strings.TrimRight(baseURL, "/"),
		client:  client,
		log:     log,
	}
}

// Kind returns executor.BackendReader.
func (b *Backend) Kind() executor.BackendKind { return executor.BackendReader }

// Fetch sends one request to Reader and maps its answer. The error is always *executor.Error.
func (b *Backend) Fetch(ctx context.Context, req executor.Request) (executor.Response, error) {
	opts := readerOptions(req)
	body, err := json.Marshal(buildBody(req.URL, req.Identity, opts))
	if err != nil {
		return executor.Response{}, executor.NewError(executor.ClassInternal, "encode reader request: "+err.Error())
	}

	dctx, cancel := context.WithTimeout(ctx, timeoutOf(opts)+deadlineMargin)
	defer cancel()

	hreq, err := http.NewRequestWithContext(dctx, http.MethodPost, b.baseURL+"/", bytes.NewReader(body))
	if err != nil {
		return executor.Response{}, executor.NewError(executor.ClassInternal, "build reader request: "+err.Error())
	}
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Accept", "application/json")
	hreq.Header.Set("x-no-cache", "true")
	if c := cookieHeader(req.Identity.Cookies); c != "" {
		hreq.Header.Set("x-set-cookie", c)
	}

	resp, err := b.client.Do(hreq)
	if err != nil {
		return executor.Response{}, transportError(ctx, dctx, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return executor.Response{}, transportError(ctx, dctx, err)
	}

	if resp.StatusCode != http.StatusOK {
		return executor.Response{}, mapFailure(resp.StatusCode, raw)
	}
	return b.mapSuccess(req, raw, opts.RespondWith)
}

// readerOptions returns the request's Reader options, or the built-in defaults when absent.
func readerOptions(req executor.Request) profile.ReaderOptions {
	if req.Reader != nil {
		return *req.Reader
	}
	return profile.BuiltinDefaults().Reader
}

// timeoutOf is the Reader timeout always sent; a non-positive one falls back to the built-in.
func timeoutOf(opts profile.ReaderOptions) time.Duration {
	if opts.Timeout > 0 {
		return opts.Timeout
	}
	return profile.BuiltinDefaults().Reader.Timeout
}

// requestBody is Reader's POST body (CrawlerOptions, camelCase).
type requestBody struct {
	URL             string            `json:"url"`
	Base            string            `json:"base"`
	CustomHeader    map[string]string `json:"customHeader,omitempty"`
	UserAgent       string            `json:"userAgent,omitempty"`
	Locale          string            `json:"locale,omitempty"`
	ProxyURL        string            `json:"proxyUrl,omitempty"`
	Engine          string            `json:"engine,omitempty"`
	RespondTiming   string            `json:"respondTiming,omitempty"`
	RespondWith     string            `json:"respondWith,omitempty"`
	TargetSelector  []string          `json:"targetSelector,omitempty"`
	RemoveSelector  []string          `json:"removeSelector,omitempty"`
	WaitForSelector []string          `json:"waitForSelector,omitempty"`
	Markdown        *markdownStyle    `json:"markdown,omitempty"`
	Timeout         int               `json:"timeout"`
}

type markdownStyle struct {
	HeadingStyle       string `json:"headingStyle,omitempty"`
	HR                 string `json:"hr,omitempty"`
	BulletListMarker   string `json:"bulletListMarker,omitempty"`
	EmDelimiter        string `json:"emDelimiter,omitempty"`
	StrongDelimiter    string `json:"strongDelimiter,omitempty"`
	LinkStyle          string `json:"linkStyle,omitempty"`
	LinkReferenceStyle string `json:"linkReferenceStyle,omitempty"`
}

func buildBody(url string, id executor.ResolvedIdentity, opts profile.ReaderOptions) requestBody {
	body := requestBody{
		URL:             url,
		Base:            "final",
		UserAgent:       id.UserAgent,
		Locale:          id.Locale,
		ProxyURL:        id.ProxyURL,
		Engine:          opts.Engine,
		RespondTiming:   opts.RespondTiming,
		RespondWith:     opts.RespondWith,
		TargetSelector:  opts.TargetSelector,
		RemoveSelector:  opts.RemoveSelector,
		WaitForSelector: opts.WaitForSelector,
		Timeout:         int(math.Ceil(timeoutOf(opts).Seconds())),
	}
	if len(id.Headers) > 0 {
		body.CustomHeader = make(map[string]string, len(id.Headers))
		for k, vs := range id.Headers {
			body.CustomHeader[k] = strings.Join(vs, ", ")
		}
	}
	if md := opts.Markdown; md != (profile.MarkdownStyle{}) {
		body.Markdown = &markdownStyle{
			HeadingStyle:       md.HeadingStyle,
			HR:                 md.HR,
			BulletListMarker:   md.BulletListMarker,
			EmDelimiter:        md.EmDelimiter,
			StrongDelimiter:    md.StrongDelimiter,
			LinkStyle:          md.LinkStyle,
			LinkReferenceStyle: md.LinkReferenceStyle,
		}
	}
	return body
}

// cookieHeader builds Reader's x-set-cookie header from the identity's cookies.
//
// Cookies go in the header, not in the setCookies body field: the pinned Reader image reads
// the header first, and a missing header still counts as present, so setCookies is always
// ignored (verified against the test Reader on 2026-12-25). Reader splits the header on ", "
// and URL-decodes each value, so "%" is escaped to keep values intact.
func cookieHeader(cookies []*http.Cookie) string {
	parts := make([]string, 0, len(cookies))
	for _, c := range cookies {
		if c == nil || c.Name == "" {
			continue
		}
		parts = append(parts, c.Name+"="+strings.ReplaceAll(c.Value, "%", "%25"))
	}
	return strings.Join(parts, ", ")
}

// contentType maps respondWith to the media type of the returned body; empty means markdown.
func contentType(respondWith string) string {
	switch respondWith {
	case "html":
		return typeHTML
	case "text":
		return typeText
	default:
		return typeMarkdown
	}
}

// transportError classifies a failure talking to Reader: the caller's cancellation wins, then
// our own deadline (a target that took too long), else Reader itself is unavailable.
func transportError(parent, dctx context.Context, err error) *executor.Error {
	switch {
	case parent.Err() != nil:
		return executor.NewError(executor.ClassCanceled, parent.Err().Error())
	case errors.Is(dctx.Err(), context.DeadlineExceeded):
		return executor.NewError(executor.ClassTargetTimeout, "reader deadline exceeded")
	default:
		return executor.NewError(executor.ClassBackendUnavailable, "reader: "+err.Error())
	}
}

type successEnvelope struct {
	Data json.RawMessage `json:"data"`
}

// successData is Reader's data object. The body is in the field named after respondWith:
// content (markdown), html or text.
type successData struct {
	URL     string `json:"url"`
	Content string `json:"content"`
	HTML    string `json:"html"`
	Text    string `json:"text"`
	Warning string `json:"warning"`
}

// body returns the data field that holds the body for respondWith.
func (d successData) body(respondWith string) string {
	switch respondWith {
	case "html":
		return d.HTML
	case "text":
		return d.Text
	default:
		return d.Content
	}
}

func (b *Backend) mapSuccess(req executor.Request, raw []byte, respondWith string) (executor.Response, error) {
	var env successEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return executor.Response{}, executor.NewError(executor.ClassReaderContract, "reader 200 body is not JSON: "+err.Error())
	}
	if d := bytes.TrimSpace(env.Data); len(d) == 0 || d[0] != '{' {
		return executor.Response{}, executor.NewError(executor.ClassReaderContract, "reader 200 body has no data object")
	}
	var data successData
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return executor.Response{}, executor.NewError(executor.ClassReaderContract, "reader data object: "+err.Error())
	}

	res := executor.Response{
		Target:      executor.TargetStatus{Class: executor.TargetOK, Code: 0},
		FinalURL:    data.URL,
		ContentType: contentType(respondWith),
		Body:        []byte(data.body(respondWith)),
	}
	found := false
	for line := range strings.SplitSeq(data.Warning, "\n") {
		if line == "" {
			continue
		}
		if m := targetStatusLine.FindStringSubmatch(line); m != nil && !found {
			code, _ := strconv.Atoi(m[1])
			res.Target = executor.TargetFromCode(code)
			found = true
			continue
		}
		host, path := redact.Target(req.URL)
		b.log.Info("reader advisory warning", "request_id", req.RequestID, "host", host, "path", path, "warning", line)
	}
	return res, nil
}

type failureEnvelope struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// mapFailure maps a non-200 Reader answer by name, then by message (executor.md, Reader result
// contract).
func mapFailure(status int, raw []byte) *executor.Error {
	var env failureEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		if status >= 500 {
			return executor.NewError(executor.ClassBackendUnavailable, fmt.Sprintf("reader %d", status))
		}
		return executor.NewError(executor.ClassReaderContract, fmt.Sprintf("reader %d body is not JSON", status))
	}
	msg := fmt.Sprintf("reader %d %s: %s", status, env.Name, env.Message)
	switch {
	case env.Name == "ServiceNodeResourceDrainError" || status >= 500:
		return executor.NewError(executor.ClassBackendUnavailable, msg)
	case status == http.StatusBadRequest && env.Name == "ParamValidationError":
		return executor.NewError(executor.ClassTargetUnreachable, msg)
	case status == http.StatusUnprocessableEntity && env.Name == "AssertionFailureError":
		switch {
		case strings.Contains(env.Message, "TimeoutError"), strings.Contains(env.Message, "Timeout was reached"):
			return executor.NewError(executor.ClassTargetTimeout, msg)
		case strings.Contains(env.Message, "file too large"):
			return executor.NewError(executor.ClassBodyTooLarge, msg)
		default:
			return executor.NewError(executor.ClassTargetUnreachable, msg)
		}
	case status == http.StatusUnavailableForLegalReasons && env.Name == "SecurityCompromiseError":
		return executor.NewError(executor.ClassTargetForbidden, msg)
	default:
		return executor.NewError(executor.ClassReaderContract, msg)
	}
}
