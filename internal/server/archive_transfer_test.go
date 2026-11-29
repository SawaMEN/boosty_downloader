package server

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type revokeArchiveRecorder struct {
	*httptest.ResponseRecorder
	revoke func()
	fired  bool
}

func (w *revokeArchiveRecorder) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if !w.fired && bytes.Contains(p, bytes.Repeat([]byte{'A'}, 64)) {
		w.fired = true
		w.revoke()
	}
	return n, err
}

func TestArchiveTransferRevocationStopsFurtherChunks(t *testing.T) {
	for _, mode := range []string{"direct-zip", "public-range", "logout-media"} {
		t.Run(mode, func(t *testing.T) {
			payload := bytes.Repeat([]byte{'A'}, 2<<20)
			app, owner, _, zipPath, _ := hashedZIPFixture(t, payload)
			id := strings.TrimSuffix(strings.TrimPrefix(zipPath, "/api/jobs/"), "/zip")
			member := testMember(t, app, "transfermember")
			mediaPath := "/library/" + id + "/media/video.bin"
			path := mediaPath
			if mode == "direct-zip" {
				path = zipPath
				testArchiveResponse(t, app, owner, "POST", "/api/jobs/"+id+"/shares", `{"username":"transfermember"}`, http.StatusOK)
			} else {
				testArchiveResponse(t, app, owner, "PUT", "/api/jobs/"+id+"/visibility", `{"everyone":true}`, http.StatusOK)
			}
			rec := &revokeArchiveRecorder{ResponseRecorder: httptest.NewRecorder()}
			rec.revoke = func() {
				switch mode {
				case "direct-zip":
					testArchiveResponse(t, app, owner, "DELETE", "/api/jobs/"+id+"/shares", `{"username":"transfermember"}`, http.StatusOK)
				case "public-range":
					testArchiveResponse(t, app, owner, "PUT", "/api/jobs/"+id+"/visibility", `{"everyone":false}`, http.StatusOK)
				case "logout-media":
					testArchiveResponse(t, app, member, "POST", "/api/account/logout", "", http.StatusOK)
				}
			}
			req := reqAs("GET", path, "", member)
			if mode == "public-range" {
				req.Header.Set("Range", "bytes=0-1048575")
			}
			app.Handler().ServeHTTP(rec, req)
			if !rec.fired {
				t.Fatal("transfer did not reach the revocation checkpoint")
			}
			if rec.Body.Len() >= 2*archiveTransferChunk {
				t.Fatalf("transfer continued after revocation: %d bytes", rec.Body.Len())
			}
			if mode == "direct-zip" {
				if _, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len())); err == nil {
					t.Fatal("revoked ZIP was finalized")
				}
			}
			want := http.StatusNotFound
			if mode == "logout-media" {
				want = http.StatusUnauthorized
			}
			testArchiveResponse(t, app, member, "GET", path, "", want)
			testArchiveResponse(t, app, owner, "GET", mediaPath, "", http.StatusOK)
		})
	}
}
