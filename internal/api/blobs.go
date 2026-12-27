package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"

	"github.com/Elven9/fetch-engine/internal/blob"
)

func (s *Server) handleBlob(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	rc, meta, err := s.blobs.Get(r.Context(), ref)
	s.obs.BlobOp(BlobGet, blobResult(err), 0)
	if err != nil {
		writeError(w, s.blobError(ref, err))
		return
	}
	defer func() { _ = rc.Close() }() // read-only; nothing to recover from a close error

	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(meta.Size, 10))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, rc); err != nil {
		s.log.Info("blob stream ended early", "ref", ref, "error", err)
	}
}

func (s *Server) handleBlobMeta(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	meta, err := s.blobs.Metadata(r.Context(), ref)
	s.obs.BlobOp(BlobMeta, blobResult(err), 0)
	if err != nil {
		writeError(w, s.blobError(ref, err))
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

func (s *Server) blobError(ref string, err error) *apiError {
	if errors.Is(err, blob.ErrNotFound) || errors.Is(err, blob.ErrInvalidRef) {
		return &apiError{status: http.StatusNotFound, code: codeBlobNotFound, msg: "no blob with this ref"}
	}
	s.log.Error("blob store failed", "ref", ref, "error", err)
	return errInternal()
}
