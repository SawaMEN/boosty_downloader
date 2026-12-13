package server

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"
)

var orbitaPlayerCompressed = func() []byte {
	data, err := ui.ReadFile("ui/orbita-player.js.gz")
	if err != nil {
		panic(err)
	}
	return data
}()

var orbitaPlayerBundle = func() []byte {
	reader, err := gzip.NewReader(bytes.NewReader(orbitaPlayerCompressed))
	if err != nil {
		panic(err)
	}
	defer reader.Close()
	data, err := io.ReadAll(reader)
	if err != nil {
		panic(err)
	}
	return data
}()

var orbitaPlayerIntegrity = func() string {
	digest := sha256.Sum256(orbitaPlayerBundle)
	return "sha256-" + base64.StdEncoding.EncodeToString(digest[:])
}()

func serveOrbitaPlayer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("Vary", "Accept-Encoding")
	bundle := orbitaPlayerBundle
	for _, encoding := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, weight, _ := strings.Cut(strings.TrimSpace(encoding), ";")
		if name == "gzip" {
			q, _ := strconv.ParseFloat(strings.TrimPrefix(strings.TrimSpace(weight), "q="), 64)
			if weight == "" || q > 0 {
				w.Header().Set("Content-Encoding", "gzip")
				bundle = orbitaPlayerCompressed
			}
			break
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(bundle)))
	_, _ = w.Write(bundle)
}
