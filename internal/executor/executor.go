package executor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Elven9/fetch-engine/internal/profile"
)

// Executor runs single attempts. It is stateless: everything stateful (backends with their
// connection pools, resolved identities) is injected.
type Executor struct {
	Backends map[BackendKind]Backend
	Identity IdentityProvider
}

// transcode is the transcoding step. Tests replace it to observe the step order.
var transcode = Transcode

// Start runs one attempt in a new goroutine and returns a channel that receives exactly one
// AttemptResult. The channel has capacity 1, so the send never blocks, and it is closed after
// the send. The lease is released as soon as the backend returns, before transcoding, and in
// every other case before the result is sent.
func (x *Executor) Start(ctx context.Context, t Task, l Lease) <-chan AttemptResult {
	ch := make(chan AttemptResult, 1)
	lease := &onceLease{lease: l}
	go func() {
		start := time.Now()
		var res AttemptResult
		defer func() {
			if p := recover(); p != nil {
				res = errResult(NewError(ClassInternal, fmt.Sprintf("panic: %v", p)))
			}
			lease.Release()
			res.RequestID = t.RequestID
			res.Attempt = t.Attempt
			res.Backend = t.Backend
			res.Duration = time.Since(start)
			ch <- res
			close(ch)
		}()
		res = x.attempt(ctx, t, lease)
	}()
	return ch
}

// attempt runs the Attempt Steps 2–9 (executor.md).
func (x *Executor) attempt(ctx context.Context, t Task, lease Lease) AttemptResult {
	if err := ctx.Err(); err != nil {
		return errResult(canceled(err))
	}
	if t.Profile == nil {
		return errResult(NewError(ClassInternal, "task has no profile"))
	}
	backend := x.Backends[t.Backend]
	if backend == nil {
		return errResult(NewError(ClassInternal, fmt.Sprintf("no backend %q", t.Backend)))
	}

	req := Request{
		RequestID: t.RequestID,
		URL:       t.URL,
		Method:    t.Method,
		Header:    t.Header.Clone(),
		Body:      t.Body,
		Identity:  x.identity(t.Profile.Identity),
	}
	switch t.Backend {
	case BackendReader:
		req.Reader = &t.Profile.Reader
	case BackendHTTP:
		req.HTTP = &t.Profile.HTTP
	}

	resp, err := backend.Fetch(ctx, req)
	lease.Release()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return errResult(canceled(ctxErr))
		}
		var e *Error
		if errors.As(err, &e) && e != nil {
			return errResult(&Error{Class: e.Class, Message: e.Message})
		}
		return errResult(NewError(ClassInternal, "backend: "+err.Error()))
	}

	content := transcode(resp.ContentType, resp.Body)
	return AttemptResult{
		Target:         resp.Target,
		FinalURL:       resp.FinalURL,
		Content:        &content,
		SessionExpired: sessionExpired(t.Profile, resp),
		RetryAfter:     resp.RetryAfter,
	}
}

// identity looks up the profile's identity. A profile without one gets an empty identity.
func (x *Executor) identity(name string) ResolvedIdentity {
	if name == "" {
		return ResolvedIdentity{}
	}
	if x.Identity == nil {
		return ResolvedIdentity{Name: name}
	}
	return x.Identity.Identity(name)
}

func sessionExpired(p *profile.Profile, resp Response) bool {
	if resp.Target.Code == 401 || resp.Target.Code == 403 {
		return true
	}
	return p.Session.LoginURL != "" && profile.MatchWildcard(p.Session.LoginURL, resp.FinalURL)
}

func canceled(err error) *Error {
	return NewError(ClassCanceled, err.Error())
}

func errResult(e *Error) AttemptResult {
	return AttemptResult{Target: TargetStatus{Class: TargetUnknown}, Err: e}
}

// onceLease releases the wrapped lease at most once. A nil lease is allowed.
type onceLease struct {
	once  sync.Once
	lease Lease
}

func (o *onceLease) Release() {
	o.once.Do(func() {
		if o.lease != nil {
			o.lease.Release()
		}
	})
}
