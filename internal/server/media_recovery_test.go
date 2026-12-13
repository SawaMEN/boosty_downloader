package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/SawaMEN/boosty_downloader/internal/boosty"
)

func recoveryPost(t *testing.T, media boosty.Media, access bool) *boosty.Post {
	t.Helper()
	raw, err := json.Marshal(media)
	if err != nil {
		t.Fatal(err)
	}
	return &boosty.Post{ID: "post", HasAccess: access, Data: []json.RawMessage{raw}}
}

func TestMediaRecoveryRenewsOnlyMatchingAsset(t *testing.T) {
	for _, mode := range []string{"success", "denied", "changed", "duplicate", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			media := boosty.Media{ID: "one", Type: "file", Title: "file.txt", URL: "https://cdn.example/old", Size: 10}
			post := recoveryPost(t, media, true)
			fresh := media
			fresh.URL = "https://cdn.example/new"
			if mode == "changed" {
				fresh.Size++
			}
			if mode == "unchanged" {
				fresh.URL = media.URL
			}
			current := recoveryPost(t, fresh, mode != "denied")
			if mode == "duplicate" {
				current.Data = append(current.Data, current.Data[0])
			}
			calls, refreshes := 0, 0
			dest := filepath.Join(t.TempDir(), "file.txt")
			fetch := func(_ context.Context, raw, byteRange, ifRange string) (*http.Response, error) {
				calls++
				if calls == 1 {
					return fakeMedia(200, "hello", map[string]string{"ETag": "\"old\""}, 10), nil
				}
				if calls == 2 {
					if byteRange != "bytes=5-" || ifRange != "\"old\"" {
						t.Fatalf("resume lost: %s %s", byteRange, ifRange)
					}
					return fakeMedia(403, "", nil, 0), nil
				}
				if raw != fresh.URL || byteRange != "" || ifRange != "" {
					t.Fatal("old partial reused for new URL")
				}
				return fakeMedia(200, "newcontent", nil, 10), nil
			}
			n, digest, err := downloadMediaWithRecovery(context.Background(), fetch, func(context.Context) (*boosty.Post, error) {
				refreshes++
				return current, nil
			}, post, media, dest, 10)
			if refreshes != 1 {
				t.Fatalf("refresh count=%d", refreshes)
			}
			if mode == "success" {
				if err != nil || n != 10 || digest != shaText("newcontent") || calls != 3 {
					t.Fatalf("recovery failed: %d %s %v", n, digest, err)
				}
			} else if err == nil || calls != 2 {
				t.Fatalf("unsafe refreshed object accepted: calls=%d err=%v", calls, err)
			} else if _, err := os.Stat(dest); !os.IsNotExist(err) {
				t.Fatal("failed recovery published a file")
			}
		})
	}
}

func TestSegmentRetryAfterShortBody(t *testing.T) {
	path := filepath.Join(t.TempDir(), "segment")
	calls := 0
	fetch := func(context.Context, string, string, string) (*http.Response, error) {
		calls++
		if calls == 1 {
			return fakeMedia(200, "short", nil, 10), nil
		}
		return fakeMedia(200, "0123456789", nil, 10), nil
	}
	n, err := fetchHLSSegment(context.Background(), fetch, "https://cdn.example/seg", path, 100)
	if err != nil || n != 10 || calls != 2 {
		t.Fatalf("segment retry failed: %d %d %v", n, calls, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "0123456789" {
		t.Fatal("retry mixed segment bytes")
	}
}

type interruptedMediaBody struct {
	reader *strings.Reader
}

func (b interruptedMediaBody) Read(p []byte) (int, error) {
	n, err := b.reader.Read(p)
	if errors.Is(err, io.EOF) {
		err = &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	}
	return n, err
}

func TestDirectDownloadRetriesConnectionResetWithRange(t *testing.T) {
	media := boosty.Media{Type: "file", URL: "https://cdn.example/download", Size: 10}
	dest := filepath.Join(t.TempDir(), "file.bin")
	calls := 0
	fetch := func(_ context.Context, _, byteRange, ifRange string) (*http.Response, error) {
		calls++
		if calls == 1 {
			res := fakeMedia(http.StatusOK, "", map[string]string{"ETag": `"v1"`}, 10)
			res.Body = io.NopCloser(interruptedMediaBody{reader: strings.NewReader("hello")})
			return res, nil
		}
		if byteRange != "bytes=5-" || ifRange != `"v1"` {
			t.Fatalf("wrong Range or If-Range: %q %q", byteRange, ifRange)
		}
		return fakeMedia(http.StatusPartialContent, "world", map[string]string{
			"ETag": `"v1"`, "Content-Range": "bytes 5-9/10",
		}, 5), nil
	}
	size, hash, err := downloadMediaWithRecovery(context.Background(), fetch, nil, recoveryPost(t, media, true), media, dest, media.Size)
	if err != nil || size != 10 || hash != shaText("helloworld") || calls != 2 {
		t.Fatalf("connection reset did not resume: size=%d hash=%s calls=%d err=%v", size, hash, calls, err)
	}
}

func TestDirectDownloadRestartsWhenRedirectTargetChanges(t *testing.T) {
	media := boosty.Media{Type: "file", URL: "https://cdn.example/download", Size: 8}
	dest := filepath.Join(t.TempDir(), "file.bin")
	calls := 0
	fetch := func(_ context.Context, _, byteRange, ifRange string) (*http.Response, error) {
		calls++
		switch calls {
		case 1:
			return mediaServedAt(fakeMedia(http.StatusOK, "old", map[string]string{"ETag": `"v1"`}, 8),
				"https://cdn-a.example/files/old"), nil
		case 2:
			if byteRange != "bytes=3-" || ifRange != `"v1"` {
				t.Fatalf("wrong Range or If-Range: %q %q", byteRange, ifRange)
			}
			return mediaServedAt(fakeMedia(http.StatusPartialContent, "fresh", map[string]string{
				"ETag": `"v1"`, "Content-Range": "bytes 3-7/8",
			}, 5), "https://cdn-b.example/files/new"), nil
		default:
			if byteRange != "" || ifRange != "" {
				t.Fatal("redirect target change did not force a full response")
			}
			return mediaServedAt(fakeMedia(http.StatusOK, "new-file", map[string]string{"ETag": `"v1"`}, 8),
				"https://cdn-b.example/files/new"), nil
		}
	}
	size, hash, err := downloadMediaWithRecovery(context.Background(), fetch, nil, recoveryPost(t, media, true), media, dest, media.Size)
	if err != nil || size != 8 || hash != shaText("new-file") || calls != 3 {
		t.Fatalf("redirect target change did not restart: size=%d hash=%s calls=%d err=%v", size, hash, calls, err)
	}
}

func TestSegmentRetryDoesNotRetryPermanentFailure(t *testing.T) {
	calls := 0
	_, err := retryMediaSegment(context.Background(), func() (int64, error) {
		calls++
		return 0, &mediaHTTPError{status: 403}
	})
	if calls != 1 || !mediaExpired(err) {
		t.Fatalf("permanent error retried: %d %v", calls, err)
	}
}

func TestMediaRecoveryRestartsUnverifiedRanges(t *testing.T) {
	for _, mode := range []string{"missing ETag", "changed ETag", "weak ETag", "range 416", "overlong chunked range", "wrong range", "encoded range"} {
		t.Run(mode, func(t *testing.T) {
			media := boosty.Media{ID: "one", Type: "file", URL: "https://cdn.example/file", Size: 10}
			post := recoveryPost(t, media, true)
			dest := filepath.Join(t.TempDir(), "file.bin")
			calls := 0
			fetch := func(_ context.Context, _ string, byteRange, ifRange string) (*http.Response, error) {
				calls++
				switch calls {
				case 1:
					return fakeMedia(200, "hello", map[string]string{"ETag": "\"old\""}, 10), nil
				case 2:
					if byteRange != "bytes=5-" || ifRange != "\"old\"" {
						t.Fatal("missing strong resume validator")
					}
					headers := map[string]string{"ETag": "\"old\"", "Content-Range": "bytes 5-9/10"}
					switch mode {
					case "missing ETag":
						delete(headers, "ETag")
					case "changed ETag":
						headers["ETag"] = "\"new\""
					case "weak ETag":
						headers["ETag"] = "W/\"old\""
					case "range 416":
						return fakeMedia(416, "", nil, 0), nil
					case "overlong chunked range":
						headers["Content-Range"] = "bytes 5-6/10"
						return fakeMedia(206, "world", headers, -1), nil
					case "wrong range":
						headers["Content-Range"] = "bytes 4-8/10"
					case "encoded range":
						headers["Content-Encoding"] = "gzip"
					}
					return fakeMedia(206, "world", headers, 5), nil
				default:
					if byteRange != "" || ifRange != "" {
						t.Fatal("unverified partial was reused")
					}
					return fakeMedia(200, "freshbytes", nil, 10), nil
				}
			}
			n, digest, err := downloadMediaWithRecovery(context.Background(), fetch, nil, post, media, dest, 10)
			if err != nil || n != 10 || digest != shaText("freshbytes") || calls != 3 {
				t.Fatalf("fresh retry failed: %d %s %d %v", n, digest, calls, err)
			}
		})
	}
}

func TestDirectResumeRequiresSameURLAndStrongETag(t *testing.T) {
	for _, mode := range []string{"new URL", "date only", "weak ETag", "valid chunked range"} {
		t.Run(mode, func(t *testing.T) {
			dest := filepath.Join(t.TempDir(), "file.bin")
			raw := "https://cdn.example/old?signature=private"
			headers := map[string]string{"ETag": "\"old\""}
			if mode == "date only" {
				headers = map[string]string{"Last-Modified": "Wed, 21 Oct 2015 07:28:00 GMT"}
			} else if mode == "weak ETag" {
				headers["ETag"] = "W/\"old\""
			}
			_, _, err := downloadFile(context.Background(), func(context.Context, string, string, string) (*http.Response, error) {
				return fakeMedia(200, "hello", headers, 10), nil
			}, raw, dest, 10)
			if !errors.Is(err, errMediaIncomplete) {
				t.Fatal("short first response was accepted", err)
			}
			if mode == "new URL" {
				raw = "https://cdn.example/new?signature=private"
			}
			want := "freshbytes"
			n, digest, err := downloadFile(context.Background(), func(_ context.Context, _, byteRange, ifRange string) (*http.Response, error) {
				if mode == "valid chunked range" {
					if byteRange != "bytes=5-" || ifRange != "\"old\"" {
						t.Fatal("valid resume lost")
					}
					want = "helloworld"
					return fakeMedia(206, "world", map[string]string{"ETag": "\"old\"", "Content-Range": "bytes 5-9/10"}, -1), nil
				}
				if byteRange != "" || ifRange != "" {
					t.Fatal("unsafe validator or different URL reused")
				}
				return fakeMedia(200, want, nil, 10), nil
			}, raw, dest, 10)
			if err != nil || n != 10 || digest != shaText(want) {
				t.Fatalf("wrong final media: %d %s %v", n, digest, err)
			}
		})
	}
}
