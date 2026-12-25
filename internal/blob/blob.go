// Package blob stores, retrieves and deletes immutable content behind opaque refs
// (blob-store.md).
package blob

import (
	"context"
	"errors"
	"io"
	"time"
)

type PutRequest struct {
	Key         string // resource key, chosen by the caller
	Version     int    // version number, chosen by the caller (>= 1)
	Data        io.Reader
	ContentType string
	SHA256      string            // hex digest the caller computed; the store verifies it
	ExpiresAt   time.Time         // a hint only; zero = keep
	Labels      map[string]string // free-form metadata
}

type Meta struct {
	Key         string            `json:"key"`
	Version     int               `json:"version"`
	ContentType string            `json:"content_type"`
	Size        int64             `json:"size"`
	SHA256      string            `json:"sha256"`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   time.Time         `json:"expires_at,omitzero"`
	Labels      map[string]string `json:"labels,omitempty"`
}

type Store interface {
	// Put writes one immutable object for (Key, Version) and returns its ref.
	Put(ctx context.Context, req PutRequest) (ref string, err error)
	// Get opens the object behind a ref. The caller must close the reader.
	Get(ctx context.Context, ref string) (io.ReadCloser, Meta, error)
	// Metadata returns only the metadata of the object behind a ref.
	Metadata(ctx context.Context, ref string) (Meta, error)
	// Delete removes the object behind a ref. Deleting a missing object is not an error.
	Delete(ctx context.Context, ref string) error
}

var (
	ErrExists     = errors.New("blob: already exists")
	ErrNotFound   = errors.New("blob: not found")
	ErrInvalidRef = errors.New("blob: invalid ref")
	ErrChecksum   = errors.New("blob: checksum mismatch")
	ErrTooLarge   = errors.New("blob: too large")
)
