// Package blobtest is the conformance suite every blob.Store must pass
// (blob-store.md: Ref Properties, Behavior, Errors).
package blobtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/blob"
)

// Run runs the conformance suite. newStore must return a fresh, empty store
// on its own medium (e.g. a new root directory) on every call.
func Run(t *testing.T, newStore func(t *testing.T) blob.Store) {
	t.Helper()

	// Ref Properties
	t.Run("RefIsNonEmpty", func(t *testing.T) { testRefIsNonEmpty(t, newStore(t)) })
	t.Run("RefResolvesToOneVersion", func(t *testing.T) { testRefResolvesToOneVersion(t, newStore(t)) })
	t.Run("RefIsImmutable", func(t *testing.T) { testRefIsImmutable(t, newStore(t)) })
	t.Run("RefIsURLSafe", func(t *testing.T) { testRefIsURLSafe(t, newStore(t)) })
	t.Run("RefIsStoreScoped", func(t *testing.T) { testRefIsStoreScoped(t, newStore(t), newStore(t)) })

	// Behavior
	t.Run("PutOfExistingKeyVersionIsErrExists", func(t *testing.T) { testNoOverwrite(t, newStore(t)) })
	t.Run("ReuseAfterDeleteIsAllowed", func(t *testing.T) { testReuseAfterDelete(t, newStore(t)) })
	t.Run("FailedPutIsAtomic", func(t *testing.T) { testFailedPutIsAtomic(t, newStore) })
	t.Run("ChecksumMismatchIsErrChecksum", func(t *testing.T) { testChecksumMismatch(t, newStore(t)) })
	t.Run("ChecksumIsCaseInsensitive", func(t *testing.T) { testChecksumCaseInsensitive(t, newStore(t)) })
	t.Run("MetaRoundTrips", func(t *testing.T) { testMetaRoundTrips(t, newStore(t)) })
	t.Run("ZeroExpiresAtRoundTrips", func(t *testing.T) { testZeroExpiresAt(t, newStore(t)) })
	t.Run("PutStreams", func(t *testing.T) { testPutStreams(t, newStore(t)) })
	t.Run("GetStreams", func(t *testing.T) { testGetStreams(t, newStore(t)) })
	t.Run("MetadataWithoutContent", func(t *testing.T) { testMetadataWithoutContent(t, newStore(t)) })
	t.Run("DeleteOfMissingIsNil", func(t *testing.T) { testDeleteOfMissing(t, newStore(t)) })
	t.Run("ConcurrentPutsOfSameKeyOneWins", func(t *testing.T) { testConcurrentPutsOneWins(t, newStore(t)) })
	t.Run("ConcurrentUseIsSafe", func(t *testing.T) { testConcurrentUse(t, newStore(t)) })
	t.Run("InvalidKeyOrVersionIsRejected", func(t *testing.T) { testInvalidKeyOrVersion(t, newStore(t)) })

	// Errors
	t.Run("DeletedRefIsErrNotFound", func(t *testing.T) { testDeletedRefIsNotFound(t, newStore(t)) })
	t.Run("GarbageRefIsErrInvalidRef", func(t *testing.T) { testGarbageRef(t, newStore(t)) })
}

// --- helpers ---

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func request(key string, version int, data []byte) blob.PutRequest {
	return blob.PutRequest{
		Key:         key,
		Version:     version,
		Data:        bytes.NewReader(data),
		ContentType: "text/plain",
		SHA256:      digest(data),
	}
}

func mustPut(t *testing.T, s blob.Store, key string, version int, data []byte) string {
	t.Helper()
	ref, err := s.Put(context.Background(), request(key, version, data))
	if err != nil {
		t.Fatalf("Put(%q, %d): %v", key, version, err)
	}
	return ref
}

func mustGet(t *testing.T, s blob.Store, ref string) ([]byte, blob.Meta) {
	t.Helper()
	rc, meta, err := s.Get(context.Background(), ref)
	if err != nil {
		t.Fatalf("Get(%q): %v", ref, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("read %q: %v", ref, err)
	}
	return data, meta
}

func wantContent(t *testing.T, s blob.Store, ref string, want []byte) {
	t.Helper()
	got, _ := mustGet(t, s, ref)
	if !bytes.Equal(got, want) {
		t.Fatalf("Get(%q) = %q, want %q", ref, got, want)
	}
}

// genReader yields n deterministic bytes without holding them in memory.
type genReader struct {
	n, off int64
}

func (g *genReader) Read(p []byte) (int, error) {
	if g.off >= g.n {
		return 0, io.EOF
	}
	if rem := g.n - g.off; int64(len(p)) > rem {
		p = p[:rem]
	}
	for i := range p {
		p[i] = byte((g.off + int64(i)) * 31 % 251)
	}
	g.off += int64(len(p))
	return len(p), nil
}

func genDigest(n int64) string {
	h := sha256.New()
	_, _ = io.Copy(h, &genReader{n: n})
	return hex.EncodeToString(h.Sum(nil))
}

// failingReader returns some bytes and then an error.
type failingReader struct {
	data []byte
	err  error
	done bool
}

func (f *failingReader) Read(p []byte) (int, error) {
	if f.done {
		return 0, f.err
	}
	f.done = true
	return copy(p, f.data), nil
}

// cancellingReader cancels its context after the first read.
type cancellingReader struct {
	cancel context.CancelFunc
	reads  int
}

func (c *cancellingReader) Read(p []byte) (int, error) {
	c.reads++
	if c.reads > 1 {
		c.cancel()
	}
	if c.reads > 1000 {
		return 0, io.EOF
	}
	return copy(p, "chunk"), nil
}

// --- Ref Properties ---

func testRefIsNonEmpty(t *testing.T, s blob.Store) {
	if ref := mustPut(t, s, "k", 1, []byte("x")); ref == "" {
		t.Fatal("Put returned an empty ref")
	}
}

func testRefResolvesToOneVersion(t *testing.T, s blob.Store) {
	r1 := mustPut(t, s, "k", 1, []byte("one"))
	r2 := mustPut(t, s, "k", 2, []byte("two"))
	r3 := mustPut(t, s, "other", 1, []byte("three"))
	if r1 == r2 || r1 == r3 || r2 == r3 {
		t.Fatalf("refs are not distinct: %q %q %q", r1, r2, r3)
	}
	for _, c := range []struct {
		ref, key string
		version  int
		data     string
	}{{r1, "k", 1, "one"}, {r2, "k", 2, "two"}, {r3, "other", 1, "three"}} {
		data, meta := mustGet(t, s, c.ref)
		if string(data) != c.data || meta.Key != c.key || meta.Version != c.version {
			t.Errorf("Get(%q) = %q (%s v%d), want %q (%s v%d)",
				c.ref, data, meta.Key, meta.Version, c.data, c.key, c.version)
		}
	}
}

func testRefIsImmutable(t *testing.T, s blob.Store) {
	ref := mustPut(t, s, "k", 1, []byte("original"))
	wantContent(t, s, ref, []byte("original"))
	_, _ = s.Put(context.Background(), request("k", 1, []byte("replacement")))
	wantContent(t, s, ref, []byte("original"))
}

func testRefIsURLSafe(t *testing.T, s blob.Store) {
	keys := []string{
		"plain", "a/b/c", "../../etc/passwd", "sp ace?q=1#frag", "100%", "日本語", "a:b:c", "\x00\n",
		strings.Repeat("long", 200),
	}
	for i, key := range keys {
		ref := mustPut(t, s, key, i+1, []byte(key))
		if ref != url.PathEscape(ref) {
			t.Errorf("ref %q for key %q needs escaping (%q)", ref, key, url.PathEscape(ref))
		}
		if strings.Contains(ref, "/") {
			t.Errorf("ref %q for key %q contains /", ref, key)
		}
		wantContent(t, s, ref, []byte(key))
	}
}

func testRefIsStoreScoped(t *testing.T, a, b blob.Store) {
	ref := mustPut(t, a, "k", 1, []byte("x"))
	ctx := context.Background()
	if _, _, err := b.Get(ctx, ref); !errors.Is(err, blob.ErrNotFound) && !errors.Is(err, blob.ErrInvalidRef) {
		t.Errorf("Get of foreign ref: err = %v, want ErrNotFound or ErrInvalidRef", err)
	}
	if _, err := b.Metadata(ctx, ref); !errors.Is(err, blob.ErrNotFound) && !errors.Is(err, blob.ErrInvalidRef) {
		t.Errorf("Metadata of foreign ref: err = %v, want ErrNotFound or ErrInvalidRef", err)
	}
}

// --- Behavior ---

func testNoOverwrite(t *testing.T, s blob.Store) {
	mustPut(t, s, "k", 1, []byte("first"))
	for _, data := range []string{"first", "second"} {
		if _, err := s.Put(context.Background(), request("k", 1, []byte(data))); !errors.Is(err, blob.ErrExists) {
			t.Errorf("second Put with %q: err = %v, want ErrExists", data, err)
		}
	}
}

func testReuseAfterDelete(t *testing.T, s blob.Store) {
	ref := mustPut(t, s, "k", 1, []byte("old"))
	if err := s.Delete(context.Background(), ref); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	ref2 := mustPut(t, s, "k", 1, []byte("new"))
	wantContent(t, s, ref2, []byte("new"))
}

func testFailedPutIsAtomic(t *testing.T, newStore func(t *testing.T) blob.Store) {
	data := []byte("good content")
	cases := []struct {
		name string
		put  func(s blob.Store) error
	}{
		{"CancelledContext", func(s blob.Store) error {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, err := s.Put(ctx, request("k", 1, []byte("bad")))
			return err
		}},
		{"ContextCancelledWhileStreaming", func(s blob.Store) error {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := request("k", 1, nil)
			req.Data = &cancellingReader{cancel: cancel}
			req.SHA256 = digest([]byte(strings.Repeat("chunk", 1000)))
			_, err := s.Put(ctx, req)
			return err
		}},
		{"FailingReader", func(s blob.Store) error {
			req := request("k", 1, []byte("bad"))
			req.Data = &failingReader{data: []byte("bad"), err: errors.New("boom")}
			_, err := s.Put(context.Background(), req)
			return err
		}},
		{"ChecksumMismatch", func(s blob.Store) error {
			req := request("k", 1, []byte("bad"))
			req.SHA256 = digest([]byte("something else"))
			_, err := s.Put(context.Background(), req)
			return err
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStore(t)
			if err := c.put(s); err == nil {
				t.Fatal("Put succeeded, want an error")
			}
			ref := mustPut(t, s, "k", 1, data)
			got, meta := mustGet(t, s, ref)
			if !bytes.Equal(got, data) || meta.SHA256 != digest(data) {
				t.Fatalf("after failed Put, Get = %q (sha %s), want %q", got, meta.SHA256, data)
			}
		})
	}
}

func testChecksumMismatch(t *testing.T, s blob.Store) {
	req := request("k", 1, []byte("data"))
	req.SHA256 = digest([]byte("other"))
	if _, err := s.Put(context.Background(), req); !errors.Is(err, blob.ErrChecksum) {
		t.Fatalf("Put: err = %v, want ErrChecksum", err)
	}
}

func testChecksumCaseInsensitive(t *testing.T, s blob.Store) {
	data := []byte("data")
	req := request("k", 1, data)
	req.SHA256 = strings.ToUpper(digest(data))
	ref, err := s.Put(context.Background(), req)
	if err != nil {
		t.Fatalf("Put with upper-case digest: %v", err)
	}
	_, meta := mustGet(t, s, ref)
	if !strings.EqualFold(meta.SHA256, digest(data)) {
		t.Fatalf("Meta.SHA256 = %q, want %q", meta.SHA256, digest(data))
	}
}

func testMetaRoundTrips(t *testing.T, s blob.Store) {
	data := []byte("<html>hello</html>")
	expires := time.Date(2027, 3, 4, 5, 6, 7, 8000, time.UTC)
	labels := map[string]string{"source_url": "https://example.com/a?b=c", "status": "200"}
	req := request("page", 3, data)
	req.ContentType = "text/html; charset=utf-8"
	req.ExpiresAt = expires
	req.Labels = maps.Clone(labels)

	before := time.Now().Add(-time.Second)
	ref, err := s.Put(context.Background(), req)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	after := time.Now().Add(time.Second)
	req.Labels["status"] = "mutated after Put"

	_, meta := mustGet(t, s, ref)
	if meta.Key != "page" || meta.Version != 3 {
		t.Errorf("Key, Version = %q, %d, want page, 3", meta.Key, meta.Version)
	}
	if meta.ContentType != req.ContentType {
		t.Errorf("ContentType = %q, want %q", meta.ContentType, req.ContentType)
	}
	if meta.Size != int64(len(data)) {
		t.Errorf("Size = %d, want %d", meta.Size, len(data))
	}
	if !strings.EqualFold(meta.SHA256, digest(data)) {
		t.Errorf("SHA256 = %q, want %q", meta.SHA256, digest(data))
	}
	if !meta.ExpiresAt.Equal(expires) {
		t.Errorf("ExpiresAt = %v, want %v", meta.ExpiresAt, expires)
	}
	if meta.CreatedAt.Before(before) || meta.CreatedAt.After(after) {
		t.Errorf("CreatedAt = %v, want between %v and %v", meta.CreatedAt, before, after)
	}
	if !maps.Equal(meta.Labels, labels) {
		t.Errorf("Labels = %v, want %v", meta.Labels, labels)
	}
}

func testZeroExpiresAt(t *testing.T, s blob.Store) {
	ref := mustPut(t, s, "k", 1, []byte("x"))
	if _, meta := mustGet(t, s, ref); !meta.ExpiresAt.IsZero() {
		t.Fatalf("ExpiresAt = %v, want zero", meta.ExpiresAt)
	}
}

const largeSize = 8 << 20

func testPutStreams(t *testing.T, s blob.Store) {
	pr, pw := io.Pipe()
	go func() {
		_, err := io.Copy(pw, &genReader{n: largeSize})
		_ = pw.CloseWithError(err)
	}()
	ref, err := s.Put(context.Background(), blob.PutRequest{
		Key: "large", Version: 1, Data: pr, SHA256: genDigest(largeSize),
	})
	if err != nil {
		t.Fatalf("Put from a stream: %v", err)
	}
	meta, err := s.Metadata(context.Background(), ref)
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if meta.Size != largeSize {
		t.Fatalf("Size = %d, want %d", meta.Size, largeSize)
	}
}

func testGetStreams(t *testing.T, s blob.Store) {
	ref, err := s.Put(context.Background(), blob.PutRequest{
		Key: "large", Version: 1, Data: &genReader{n: largeSize}, SHA256: genDigest(largeSize),
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	rc, _, err := s.Get(context.Background(), ref)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	n, err := io.CopyBuffer(h, struct{ io.Reader }{rc}, make([]byte, 4096))
	if err != nil {
		t.Fatalf("read stream: %v", err)
	}
	if n != largeSize || hex.EncodeToString(h.Sum(nil)) != genDigest(largeSize) {
		t.Fatalf("streamed %d bytes with a different digest, want %d matching bytes", n, largeSize)
	}
}

func testMetadataWithoutContent(t *testing.T, s blob.Store) {
	req := request("k", 1, []byte("content"))
	req.Labels = map[string]string{"a": "b"}
	ref, err := s.Put(context.Background(), req)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	_, want := mustGet(t, s, ref)
	got, err := s.Metadata(context.Background(), ref)
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if fmt.Sprintf("%+v", normalize(got)) != fmt.Sprintf("%+v", normalize(want)) {
		t.Fatalf("Metadata = %+v, Get meta = %+v", got, want)
	}
}

func normalize(m blob.Meta) blob.Meta {
	m.CreatedAt = m.CreatedAt.UTC()
	m.ExpiresAt = m.ExpiresAt.UTC()
	return m
}

func testDeleteOfMissing(t *testing.T, s blob.Store) {
	ref := mustPut(t, s, "k", 1, []byte("x"))
	for i := range 2 {
		if err := s.Delete(context.Background(), ref); err != nil {
			t.Fatalf("Delete #%d: %v", i+1, err)
		}
	}
}

func testConcurrentPutsOneWins(t *testing.T, s blob.Store) {
	const n = 16
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		wins     []string
		failures []error
	)
	for i := range n {
		wg.Go(func() {
			ref, err := s.Put(context.Background(), request("race", 1, fmt.Appendf(nil, "writer %d", i)))
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, err)
				return
			}
			wins = append(wins, ref)
		})
	}
	wg.Wait()
	if len(wins) != 1 {
		t.Fatalf("%d Puts succeeded, want exactly 1 (errors: %v)", len(wins), failures)
	}
	for _, err := range failures {
		if !errors.Is(err, blob.ErrExists) {
			t.Errorf("losing Put: err = %v, want ErrExists", err)
		}
	}
	data, _ := mustGet(t, s, wins[0])
	if !strings.HasPrefix(string(data), "writer ") {
		t.Fatalf("winner content = %q", data)
	}
}

func testConcurrentUse(t *testing.T, s blob.Store) {
	const workers, rounds = 8, 20
	ctx := context.Background()
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for r := range rounds {
				key := fmt.Sprintf("w%d", w)
				data := fmt.Appendf(nil, "worker %d round %d", w, r)
				ref, err := s.Put(ctx, request(key, r+1, data))
				if err != nil {
					t.Errorf("Put: %v", err)
					return
				}
				rc, _, err := s.Get(ctx, ref)
				if err != nil {
					t.Errorf("Get: %v", err)
					return
				}
				got, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil || !bytes.Equal(got, data) {
					t.Errorf("Get = %q, %v, want %q", got, err, data)
				}
				if _, err := s.Metadata(ctx, ref); err != nil {
					t.Errorf("Metadata: %v", err)
				}
				if r%2 == 0 {
					if err := s.Delete(ctx, ref); err != nil {
						t.Errorf("Delete: %v", err)
					}
				}
			}
		})
	}
	wg.Wait()
}

func testInvalidKeyOrVersion(t *testing.T, s blob.Store) {
	for _, c := range []struct {
		name    string
		key     string
		version int
	}{{"EmptyKey", "", 1}, {"VersionZero", "k", 0}, {"NegativeVersion", "k", -1}} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := s.Put(context.Background(), request(c.key, c.version, []byte("x"))); err == nil {
				t.Fatal("Put succeeded, want an error")
			}
		})
	}
}

// --- Errors ---

func testDeletedRefIsNotFound(t *testing.T, s blob.Store) {
	ref := mustPut(t, s, "k", 1, []byte("x"))
	if err := s.Delete(context.Background(), ref); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, _, err := s.Get(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Get: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Metadata(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Metadata: err = %v, want ErrNotFound", err)
	}
}

func testGarbageRef(t *testing.T, s blob.Store) {
	mustPut(t, s, "k", 1, []byte("x"))
	ctx := context.Background()
	for _, ref := range []string{"../../etc/passwd", "", "%2F", "/", ".", "..", "a/b", "not a ref!"} {
		t.Run(fmt.Sprintf("%q", ref), func(t *testing.T) {
			if _, _, err := s.Get(ctx, ref); !errors.Is(err, blob.ErrInvalidRef) {
				t.Errorf("Get: err = %v, want ErrInvalidRef", err)
			}
			if _, err := s.Metadata(ctx, ref); !errors.Is(err, blob.ErrInvalidRef) {
				t.Errorf("Metadata: err = %v, want ErrInvalidRef", err)
			}
			if err := s.Delete(ctx, ref); !errors.Is(err, blob.ErrInvalidRef) {
				t.Errorf("Delete: err = %v, want ErrInvalidRef", err)
			}
		})
	}
}
