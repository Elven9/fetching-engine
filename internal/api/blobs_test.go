package api

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

	"github.com/Elven9/fetch-engine/internal/blob"
)

func storeOne(t *testing.T, h *harness) string {
	t.Helper()
	rec := h.fetch(`{"url":"https://example.com/data.csv","mode":"stored"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("storing failed: %d %s", rec.Code, rec.Body)
	}
	return decodeMap(t, rec.Body.Bytes())["blob"].(map[string]any)["ref"].(string)
}

func TestBlobIsStreamedWithItsStoredContentType(t *testing.T) {
	h := newHarness("")
	ref := storeOne(t, h)

	rec := h.do(http.MethodGet, "/v1/blobs/"+ref, "", nil)

	if rec.Code != http.StatusOK {
		t.Fatalf("status %d; body %s", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "8" {
		t.Errorf("Content-Length = %q, want 8", cl)
	}
	if rec.Body.String() != "a,b\n1,2\n" {
		t.Errorf("body = %q", rec.Body)
	}
}

func TestBlobMetaReturnsTheMetadata(t *testing.T) {
	h := newHarness("")
	ref := storeOne(t, h)

	rec := h.do(http.MethodGet, "/v1/blobs/"+ref+"/meta", "", nil)

	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, type %q; body %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	got := decodeMap(t, rec.Body.Bytes())
	if got["content_type"] != "text/csv; charset=utf-8" || got["size"] != float64(8) || got["version"] != float64(1) {
		t.Errorf("meta = %v", got)
	}
	wantLabels := map[string]any{"url": "https://example.com/data.csv", "final_url": "https://example.com/final.csv", "backend": "http", "target_code": "200"}
	if !reflect.DeepEqual(got["labels"], wantLabels) {
		t.Errorf("labels = %v", got["labels"])
	}
}

func TestMissingOrInvalidBlobRefIsBlobNotFound(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		path string
	}{
		{"unknown blob", nil, "/v1/blobs/nope"},
		{"unknown blob meta", nil, "/v1/blobs/nope/meta"},
		{"invalid ref", blob.ErrInvalidRef, "/v1/blobs/..."},
		{"invalid ref meta", blob.ErrInvalidRef, "/v1/blobs/.../meta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness("")
			h.store.getErr = tc.err

			wantError(t, h.do(http.MethodGet, tc.path, "", nil), http.StatusNotFound, codeBlobNotFound, "")
		})
	}
}

func TestBlobStoreFailureIsInternal(t *testing.T) {
	h := newHarness("")
	h.store.getErr = errors.New("io error")

	wantError(t, h.do(http.MethodGet, "/v1/blobs/x", "", nil), http.StatusInternalServerError, codeInternal, "")
}
