package blob

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	objectsDir = "objects"
	tempDir    = "tmp"
	metaSuffix = ".meta.json"

	// tempMaxAge is the age after which NewFS treats a temporary file as
	// left over from a crashed Put and deletes it.
	tempMaxAge = time.Hour
)

// FS is a Store on the local filesystem (blob-store.md, "v0.1 Implementation").
//
// Every object is a content file plus a .meta.json sidecar in <root>/objects,
// both named after a hash of (Key, Version). Puts stream into <root>/tmp first
// and are committed with hard links, which never overwrite. An object without
// its sidecar counts as missing.
type FS struct {
	objects string
	tmp     string

	// mu serializes commits and deletes, so that a Put that replaces an
	// orphaned content file can't race a Delete of the same object.
	mu sync.Mutex
}

var _ Store = (*FS)(nil)

// NewFS opens (and creates if needed) a filesystem store under root and
// deletes temporary files older than one hour left behind by earlier runs.
func NewFS(root string) (*FS, error) {
	if root == "" {
		return nil, errors.New("blob: empty root")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("blob: resolve root: %w", err)
	}
	f := &FS{
		objects: filepath.Join(abs, objectsDir),
		tmp:     filepath.Join(abs, tempDir),
	}
	for _, dir := range []string{f.objects, f.tmp} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("blob: create %s: %w", dir, err)
		}
	}
	if err := f.cleanTemp(time.Now()); err != nil {
		return nil, err
	}
	return f, nil
}

// cleanTemp deletes temporary files last modified more than tempMaxAge
// before now. Younger files may belong to a Put still in progress.
func (f *FS) cleanTemp(now time.Time) error {
	entries, err := os.ReadDir(f.tmp)
	if err != nil {
		return fmt.Errorf("blob: list temp files: %w", err)
	}
	cutoff := now.Add(-tempMaxAge)
	for _, e := range entries {
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("blob: stat temp file: %w", err)
		}
		if !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(f.tmp, e.Name())); err != nil {
			return fmt.Errorf("blob: remove temp file: %w", err)
		}
	}
	return nil
}

// Put streams req.Data into a temporary file while hashing it, verifies the
// digest and commits content and sidecar without overwriting.
func (f *FS) Put(ctx context.Context, req PutRequest) (string, error) {
	if req.Key == "" {
		return "", errors.New("blob: empty key")
	}
	if req.Version < 1 {
		return "", fmt.Errorf("blob: version %d < 1", req.Version)
	}
	if req.Data == nil {
		return "", errors.New("blob: nil data")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	h := sha256.New()
	var size int64
	content, err := f.writeTemp("put-*", func(w io.Writer) error {
		n, err := io.Copy(io.MultiWriter(w, h), ctxReader{ctx: ctx, r: req.Data})
		size = n
		if err != nil {
			return fmt.Errorf("blob: read data: %w", err)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	defer removeQuiet(content)

	sum := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(sum, req.SHA256) {
		return "", fmt.Errorf("%w: got %s, want %s", ErrChecksum, sum, req.SHA256)
	}

	meta := Meta{
		Key:         req.Key,
		Version:     req.Version,
		ContentType: req.ContentType,
		Size:        size,
		SHA256:      sum,
		CreatedAt:   time.Now().UTC(),
		ExpiresAt:   req.ExpiresAt,
		Labels:      maps.Clone(req.Labels),
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		return "", fmt.Errorf("blob: encode metadata: %w", err)
	}
	sidecar, err := f.writeTemp("meta-*", func(w io.Writer) error {
		_, err := w.Write(metaJSON)
		return err
	})
	if err != nil {
		return "", err
	}
	defer removeQuiet(sidecar)

	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := f.commit(objectName(req.Key, req.Version), content, sidecar); err != nil {
		return "", err
	}
	return encodeRef(req.Key, req.Version), nil
}

// writeTemp creates a temporary file, fills it with write, fsyncs and closes
// it. On error the file is removed.
func (f *FS) writeTemp(pattern string, write func(io.Writer) error) (path string, err error) {
	file, err := os.CreateTemp(f.tmp, pattern)
	if err != nil {
		return "", fmt.Errorf("blob: create temp file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			removeQuiet(file.Name())
		}
	}()
	if err := write(file); err != nil {
		return "", err
	}
	if err := file.Sync(); err != nil {
		return "", fmt.Errorf("blob: sync temp file: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("blob: close temp file: %w", err)
	}
	return file.Name(), nil
}

// commit links the content and then the sidecar into place. The object
// becomes visible with the sidecar link; if that fails the content is removed.
func (f *FS) commit(name, contentTmp, sidecarTmp string) error {
	content, sidecar := f.paths(name)

	f.mu.Lock()
	defer f.mu.Unlock()

	if _, err := os.Lstat(sidecar); err == nil {
		return ErrExists
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("blob: stat sidecar: %w", err)
	}
	if err := os.Link(contentTmp, content); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("blob: commit content: %w", err)
		}
		// Content without a sidecar is a leftover of a failed commit or
		// delete; it counts as missing, so replace it.
		if err := os.Remove(content); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("blob: remove orphaned content: %w", err)
		}
		if err := os.Link(contentTmp, content); err != nil {
			return fmt.Errorf("blob: commit content: %w", err)
		}
	}
	if err := os.Link(sidecarTmp, sidecar); err != nil {
		removeQuiet(content)
		if errors.Is(err, fs.ErrExist) {
			return ErrExists
		}
		return fmt.Errorf("blob: commit sidecar: %w", err)
	}
	return nil
}

// Get opens the content behind ref. The returned reader streams from disk.
func (f *FS) Get(ctx context.Context, ref string) (io.ReadCloser, Meta, error) {
	name, err := refName(ref)
	if err != nil {
		return nil, Meta{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, Meta{}, err
	}
	meta, err := f.readMeta(name)
	if err != nil {
		return nil, Meta{}, err
	}
	content, _ := f.paths(name)
	file, err := os.Open(content)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, Meta{}, ErrNotFound
	}
	if err != nil {
		return nil, Meta{}, fmt.Errorf("blob: open content: %w", err)
	}
	return file, meta, nil
}

// Metadata reads only the sidecar of the object behind ref.
func (f *FS) Metadata(ctx context.Context, ref string) (Meta, error) {
	name, err := refName(ref)
	if err != nil {
		return Meta{}, err
	}
	if err := ctx.Err(); err != nil {
		return Meta{}, err
	}
	return f.readMeta(name)
}

// Delete removes the sidecar first (the object is gone from then on) and then
// the content. Deleting a missing object is not an error.
func (f *FS) Delete(ctx context.Context, ref string) error {
	name, err := refName(ref)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	content, sidecar := f.paths(name)

	f.mu.Lock()
	defer f.mu.Unlock()

	if err := os.Remove(sidecar); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("blob: remove sidecar: %w", err)
	}
	if err := os.Remove(content); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("blob: remove content: %w", err)
	}
	return nil
}

func (f *FS) readMeta(name string) (Meta, error) {
	_, sidecar := f.paths(name)
	data, err := os.ReadFile(sidecar)
	if errors.Is(err, fs.ErrNotExist) {
		return Meta{}, ErrNotFound
	}
	if err != nil {
		return Meta{}, fmt.Errorf("blob: read sidecar: %w", err)
	}
	var meta Meta
	if err := json.Unmarshal(data, &meta); err != nil {
		return Meta{}, fmt.Errorf("blob: decode sidecar: %w", err)
	}
	return meta, nil
}

func (f *FS) paths(name string) (content, sidecar string) {
	content = filepath.Join(f.objects, name)
	return content, content + metaSuffix
}

// Ref format: unpadded base64url of "<version>:<key>". It only uses
// [A-Za-z0-9_-], so it is a URL path segment as is. On disk the object is
// named after the SHA-256 of the same payload, which keeps file names short
// and makes path traversal through a ref impossible.

func refPayload(key string, version int) string {
	return strconv.Itoa(version) + ":" + key
}

func encodeRef(key string, version int) string {
	return base64.RawURLEncoding.EncodeToString([]byte(refPayload(key, version)))
}

func objectName(key string, version int) string {
	sum := sha256.Sum256([]byte(refPayload(key, version)))
	return hex.EncodeToString(sum[:])
}

// decodeRef parses a ref and rejects anything encodeRef would not produce.
func decodeRef(ref string) (key string, version int, err error) {
	if ref == "" {
		return "", 0, ErrInvalidRef
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(ref)
	if err != nil || base64.RawURLEncoding.EncodeToString(b) != ref {
		return "", 0, ErrInvalidRef
	}
	vs, key, ok := strings.Cut(string(b), ":")
	if !ok || key == "" {
		return "", 0, ErrInvalidRef
	}
	version, err = strconv.Atoi(vs)
	if err != nil || version < 1 || strconv.Itoa(version) != vs {
		return "", 0, ErrInvalidRef
	}
	return key, version, nil
}

func refName(ref string) (string, error) {
	key, version, err := decodeRef(ref)
	if err != nil {
		return "", err
	}
	return objectName(key, version), nil
}

// ctxReader fails reads once ctx is done, so a cancelled Put stops streaming.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func removeQuiet(path string) {
	_ = os.Remove(path)
}
