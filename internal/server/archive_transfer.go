package server

import (
	"errors"
	"io"
	"net/http"
)

const archiveTransferChunk = 64 << 10

var errArchiveTransferRevoked = errors.New("archive transfer access revoked")

// Initial admission uses the full storage guard. During streaming, inspect
// the committed in-process ACL under Storage.mu, without re-scanning the
// entire SQL inventory for each chunk. A quarantined store denies reads.
// No lock is held across a potentially blocking network write.
func (s *Storage) archiveTransferJob(original Job, userID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.primaryFatal != nil {
		return false
	}
	j := s.jobs[original.ID]
	if j == nil || j.DeletedAt != nil || j.OwnerID != original.OwnerID ||
		j.Author != original.Author || j.PostID != original.PostID ||
		!j.CreatedAt.Equal(original.CreatedAt) || (j.State != "done" && j.State != "partial") {
		return false
	}
	return j.OwnerID == userID || j.SharedForAll || contains(j.SharedWith, userID)
}

type archiveTransferWriter struct {
	http.ResponseWriter
	allowed func() bool
	revoked bool
}

func (w *archiveTransferWriter) permitted() bool {
	if !w.revoked && !w.allowed() {
		w.revoked = true
	}
	return !w.revoked
}

// A completed revocation prevents subsequent chunks. Bytes already sent,
// including one in-flight write and network buffers, cannot be recalled.
func (w *archiveTransferWriter) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		if !w.permitted() {
			return total, errArchiveTransferRevoked
		}
		chunk := p[:min(len(p), archiveTransferChunk)]
		n, err := w.ResponseWriter.Write(chunk)
		total += n
		if err != nil {
			return total, err
		}
		if n != len(chunk) {
			return total, io.ErrShortWrite
		}
		p = p[n:]
	}
	return total, nil
}

func (a *App) archiveTransfer(w http.ResponseWriter, r *http.Request, job Job) *archiveTransferWriter {
	userID, token := principal(r).ID, sessionToken(r)
	return &archiveTransferWriter{
		ResponseWriter: w,
		allowed: func() bool {
			if r.Context().Err() != nil {
				return false
			}
			user, ok := a.accounts.current(token)
			if !ok || user.ID != userID {
				return false
			}
			if job.OwnerID != userID && !a.accounts.allowed(userID, "browseShared") {
				return false
			}
			return a.store.archiveTransferJob(job, userID)
		},
	}
}
