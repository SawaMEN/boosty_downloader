package server

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSelectedArchiveMediaZIP(t *testing.T) {
	payload := []byte("selected data")
	app, owner, clip, path, _ := hashedZIPFixture(t, payload)
	path = strings.TrimSuffix(path, "/zip") + "/selected.zip"
	body := testArchiveResponse(t, app, owner, "GET", path+"?file=video.bin", "", http.StatusOK)
	if got := zipMediaPayload(t, body); !bytes.Equal(got, payload) {
		t.Fatal("selected media changed")
	}
	z, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil || len(z.File) != 1 {
		t.Fatal("ZIP contains unselected entries")
	}
	for _, query := range []string{"", "?file=video.bin&file=video.bin", "?file=..%2Fjobs.json", "?file=video.bin&extra=1"} {
		testArchiveResponse(t, app, owner, "GET", path+query, "", http.StatusBadRequest)
	}
	testArchiveResponse(t, app, owner, "GET", path+"?file=index.html", "", http.StatusNotFound)
	member := testMember(t, app, "selectedmember")
	testArchiveResponse(t, app, member, "GET", path+"?file=video.bin", "", http.StatusNotFound)
	if err := os.WriteFile(clip, bytes.Repeat([]byte("X"), len(payload)), 0600); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, reqAs("GET", path+"?file=video.bin", "", owner))
	if _, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len())); err == nil {
		t.Fatal("corrupt media produced a finalized ZIP")
	}
}
