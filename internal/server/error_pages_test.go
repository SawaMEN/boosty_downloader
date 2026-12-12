package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBrandedErrorPagesAndContentNegotiation(t *testing.T) {
	app, err := New(Config{AdminUser: "admin", AdminPassword: "strong-password-123", SecretKey: testKey(t), DataDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	h := app.Handler()
	for _, path := range []string{"/missing-page?token=do-not-reflect", "/library/"} {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Accept", "text/html,application/xhtml+xml")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != http.StatusNotFound || !strings.Contains(body, "Страница не найдена") ||
			!strings.Contains(body, "/ui/style.css?v="+uiVersion) || !strings.Contains(body, "href=\"/#library\"") ||
			strings.Contains(body, "do-not-reflect") || strings.Contains(body, "<script") ||
			!strings.Contains(w.Header().Get("Content-Type"), "text/html") ||
			w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Content-Security-Policy") == "" {
			t.Fatalf("unexpected document error: %d %v %s", w.Code, w.Header(), body)
		}
	}
	r := httptest.NewRequest(http.MethodHead, "/missing-page", nil)
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || w.Body.Len() != 0 {
		t.Fatal("HEAD must retain status without a body")
	}
	r = httptest.NewRequest(http.MethodGet, "/api/jobs", nil)
	r.Header.Set("Accept", "text/html")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("Content-Type"), "application/json") {
		t.Fatal("API response was replaced by HTML")
	}
	r = httptest.NewRequest(http.MethodGet, "/ui/not-found.css", nil)
	r.Header.Set("Accept", "text/html")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusNotFound || strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatal("asset error was replaced by HTML")
	}
	r = httptest.NewRequest(http.MethodGet, "/library/missing/index.html", nil)
	r.Header.Set("Sec-Fetch-Dest", "document")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "Необходимо войти") {
		t.Fatal("expired session page missing")
	}
}

func TestBrandedConflictAndRangeIsolation(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/library/example/index.html", nil)
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	if !writeBrowserError(w, r, http.StatusConflict) || w.Code != http.StatusConflict ||
		!strings.Contains(w.Body.String(), "Повторить попытку") {
		t.Fatal("conflict page missing retry action")
	}
	r.Header.Set("Range", "bytes=0-100")
	w = httptest.NewRecorder()
	if writeBrowserError(w, r, http.StatusNotFound) || w.Body.Len() != 0 {
		t.Fatal("Range request must not receive document HTML")
	}
}

func TestBrandedServerErrorsKeepStatusAndDoNotLeak(t *testing.T) {
	for _, tc := range []struct {
		code  int
		title string
	}{
		{500, "Внутренняя ошибка сервера"},
		{502, "Нет ответа от сервера"},
		{503, "Сервис временно недоступен"},
	} {
		h := withDocumentErrors(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "6")
			fail(w, tc.code, "private backend diagnostic")
		}))
		for _, path := range []string{"/library/example/index.html", "/api/jobs"} {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Header.Set("Accept", "text/html")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.code {
				t.Fatalf("status changed: %d", w.Code)
			}
			if path == "/api/jobs" {
				if !strings.Contains(w.Header().Get("Content-Type"), "application/json") {
					t.Fatal("API changed to HTML")
				}
				continue
			}
			if !strings.Contains(w.Body.String(), tc.title) || strings.Contains(w.Body.String(), "private backend diagnostic") ||
				w.Header().Get("Content-Length") != "" || !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("incorrect branded error %d: %s", tc.code, w.Body.String())
			}
		}
	}
}

func TestBrandedDocumentPanicBeforeCommit(t *testing.T) {
	h := withDocumentErrors(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("private panic value")
	}))
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Accept", "text/html")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 500 || !strings.Contains(w.Body.String(), "Внутренняя ошибка сервера") ||
		strings.Contains(w.Body.String(), "private panic value") {
		t.Fatal("panic leaked or was not handled")
	}
}
