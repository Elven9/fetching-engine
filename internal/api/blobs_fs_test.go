package api

import (
	"net/http"
	"testing"

	"github.com/Elven9/fetch-engine/internal/blob"
)

// newFSHarness is a harness whose blob routes use the real filesystem store.
func newFSHarness(t *testing.T) *harness {
	t.Helper()
	fs, err := blob.NewFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{adm: &fakeAdmission{}}
	h.sched = &fakeScheduler{submit: returns(doneResult(textContent("a,b\n1,2\n")))}
	h.srv = New(Config{Admission: h.adm, Scheduler: h.sched, Blobs: fs})
	return h
}

func TestStoredResultIsServedBackFromTheFilesystemStore(t *testing.T) {
	h := newFSHarness(t)
	ref := storeOne(t, h)

	rec := h.do(http.MethodGet, "/v1/blobs/"+ref, "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "a,b\n1,2\n" {
		t.Fatalf("status %d, body %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Errorf("Content-Type = %q", ct)
	}

	meta := h.do(http.MethodGet, "/v1/blobs/"+ref+"/meta", "", nil)
	got := decodeMap(t, meta.Body.Bytes())
	if meta.Code != http.StatusOK || got["size"] != float64(8) || got["version"] != float64(1) {
		t.Errorf("meta status %d, body %v", meta.Code, got)
	}
	if _, ok := got["expires_at"]; ok {
		t.Errorf("meta has expires_at %v for a blob stored without expiry", got["expires_at"])
	}
}

func TestUnknownOrForgedRefIsBlobNotFoundOnTheFilesystemStore(t *testing.T) {
	h := newFSHarness(t)
	// "MTpub3Bl" is a well-formed ref (base64url "1:nope") that was never stored; "bm9wZQ" and
	// "x.y" are not refs this store issues.
	for _, ref := range []string{"MTpub3Bl", "bm9wZQ", "x.y"} {
		for _, path := range []string{"/v1/blobs/" + ref, "/v1/blobs/" + ref + "/meta"} {
			wantError(t, h.do(http.MethodGet, path, "", nil), http.StatusNotFound, codeBlobNotFound, "")
		}
	}
}
