package blob_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Elven9/fetch-engine/internal/blob"
	"github.com/Elven9/fetch-engine/internal/blob/blobtest"
)

func TestFSConformance(t *testing.T) {
	blobtest.Run(t, func(t *testing.T) blob.Store { return newFS(t, t.TempDir()) })
}

func newFS(t *testing.T, root string) *blob.FS {
	t.Helper()
	s, err := blob.NewFS(root)
	if err != nil {
		t.Fatalf("NewFS: %v", err)
	}
	return s
}

func put(t *testing.T, s *blob.FS, key string, version int, data []byte) string {
	t.Helper()
	sum := sha256.Sum256(data)
	ref, err := s.Put(context.Background(), blob.PutRequest{
		Key: key, Version: version, Data: bytes.NewReader(data), SHA256: hex.EncodeToString(sum[:]),
	})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	return ref
}

func writeTemp(t *testing.T, root, name string, age time.Duration) string {
	t.Helper()
	dir := filepath.Join(root, "tmp")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Now().Add(-age)
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewFSDeletesTempFilesOlderThanOneHour(t *testing.T) {
	root := t.TempDir()
	old := writeTemp(t, root, "put-old", 61*time.Minute)
	newFS(t, root)
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old temp file still there (stat err = %v)", err)
	}
}

func TestNewFSKeepsYoungTempFiles(t *testing.T) {
	root := t.TempDir()
	young := writeTemp(t, root, "put-young", 59*time.Minute)
	newFS(t, root)
	if _, err := os.Stat(young); err != nil {
		t.Fatalf("young temp file was removed: %v", err)
	}
}

func TestObjectWithoutSidecarIsNotFound(t *testing.T) {
	s := newFS(t, t.TempDir())
	ref := put(t, s, "k", 1, []byte("x"))
	_, sidecar, err := s.ObjectPaths(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Get: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Metadata(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Metadata: err = %v, want ErrNotFound", err)
	}
}

func TestPutReplacesContentWithoutSidecar(t *testing.T) {
	s := newFS(t, t.TempDir())
	ref := put(t, s, "k", 1, []byte("orphan"))
	_, sidecar, _ := s.ObjectPaths(ref)
	if err := os.Remove(sidecar); err != nil {
		t.Fatal(err)
	}
	ref = put(t, s, "k", 1, []byte("fresh"))
	rc, _, err := s.Get(context.Background(), ref)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = rc.Close() }()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(rc); err != nil || buf.String() != "fresh" {
		t.Fatalf("Get = %q, %v, want fresh", buf.String(), err)
	}
}

func TestMetadataReadsOnlySidecar(t *testing.T) {
	s := newFS(t, t.TempDir())
	ref := put(t, s, "k", 1, []byte("content"))
	content, _, _ := s.ObjectPaths(ref)
	if err := os.Remove(content); err != nil {
		t.Fatal(err)
	}
	meta, err := s.Metadata(context.Background(), ref)
	if err != nil {
		t.Fatalf("Metadata: %v", err)
	}
	if meta.Key != "k" || meta.Size != int64(len("content")) {
		t.Fatalf("Metadata = %+v", meta)
	}
}

func TestNeverStoredRefIsNotFound(t *testing.T) {
	s := newFS(t, t.TempDir())
	ref := blob.EncodeRef("never", 1)
	if _, _, err := s.Get(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Get: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Metadata(context.Background(), ref); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Metadata: err = %v, want ErrNotFound", err)
	}
	if err := s.Delete(context.Background(), ref); err != nil {
		t.Errorf("Delete: %v", err)
	}
}

func TestFailedPutLeavesNoFiles(t *testing.T) {
	root := t.TempDir()
	s := newFS(t, root)
	_, err := s.Put(context.Background(), blob.PutRequest{
		Key: "k", Version: 1, Data: bytes.NewReader([]byte("data")), SHA256: "00",
	})
	if !errors.Is(err, blob.ErrChecksum) {
		t.Fatalf("Put: err = %v, want ErrChecksum", err)
	}
	for _, dir := range []string{"tmp", "objects"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("%s holds %d files after a failed Put", dir, len(entries))
		}
	}
}

func TestSuccessfulPutLeavesNoTempFiles(t *testing.T) {
	root := t.TempDir()
	s := newFS(t, root)
	put(t, s, "k", 1, []byte("data"))
	entries, err := os.ReadDir(filepath.Join(root, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("tmp holds %d files after a successful Put", len(entries))
	}
}

func TestRefsNotIssuedByTheFormatAreInvalid(t *testing.T) {
	s := newFS(t, t.TempDir())
	valid := put(t, s, "k", 1, []byte("x"))
	enc := base64.RawURLEncoding.EncodeToString
	for name, ref := range map[string]string{
		"Padded":           base64.URLEncoding.EncodeToString([]byte("1:key")),
		"StdAlphabet":      base64.RawStdEncoding.EncodeToString([]byte("1:\xfb\xff")),
		"NoSeparator":      enc([]byte("1key")),
		"EmptyKey":         enc([]byte("1:")),
		"VersionZero":      enc([]byte("0:key")),
		"NegativeVersion":  enc([]byte("-1:key")),
		"LeadingZero":      enc([]byte("01:key")),
		"PlusSign":         enc([]byte("+1:key")),
		"NonNumeric":       enc([]byte("x:key")),
		"NonCanonicalTail": "MTprZR", // "1:ke" is MTprZQ; R sets padding bits
		"Traversal":        "../" + valid,
	} {
		t.Run(name, func(t *testing.T) {
			if _, _, err := s.Get(context.Background(), ref); !errors.Is(err, blob.ErrInvalidRef) {
				t.Errorf("Get(%q): err = %v, want ErrInvalidRef", ref, err)
			}
		})
	}
}
