package server

import (
	"bytes"
	"html/template"
	"mime"
	"net/http"
	"strconv"
	"strings"
)

var errorPageTemplate = template.Must(template.ParseFS(ui, "ui/error.html"))

type errorPageData struct {
	Code        int
	Title       string
	Description string
	Hint        string
	Primary     string
	Retry       bool
	Version     string
}

func errorPageFor(code int) errorPageData {
	page := errorPageData{Code: code, Primary: "На главную", Version: uiVersion}
	switch code {
	case http.StatusUnauthorized:
		page.Title = "Необходимо войти"
		page.Description = "Для просмотра этого раздела нужна активная сессия Boosty Downloader."
		page.Hint = "Войдите в аккаунт и снова откройте нужную публикацию."
		page.Primary = "Перейти ко входу"
	case http.StatusForbidden:
		page.Title = "Доступ ограничен"
		page.Description = "Этот запрос не может быть выполнен."
		page.Hint = "Откройте приложение заново и проверьте свои права доступа."
	case http.StatusNotFound:
		page.Title = "Страница не найдена"
		page.Description = "Похоже, эта публикация потерялась среди звёзд."
		page.Hint = "Возможно, ссылка устарела, архив был удалён или страница перемещена. Проверьте адрес либо откройте медиатеку."
	case http.StatusConflict:
		page.Title = "Архив временно недоступен"
		page.Description = "Сейчас архив обновляется или восстанавливается."
		page.Hint = "Повторите попытку после завершения операции. Другие разделы приложения остаются доступны."
		page.Retry = true
	default:
		page.Title = "Не удалось открыть страницу"
		page.Description = "При обработке запроса произошла ошибка."
		page.Hint = "Вернитесь на главную страницу и повторите попытку."
	}
	return page
}

// Never substitute HTML for API responses, assets or Range requests.
func wantsErrorDocument(r *http.Request) bool {
	path := r.URL.Path
	if path == "/api" || strings.HasPrefix(path, "/api/") ||
		strings.HasPrefix(path, "/ui/") || path == "/sw.js" || path == "/healthz" ||
		r.Header.Get("Range") != "" {
		return false
	}
	if dest := r.Header.Get("Sec-Fetch-Dest"); dest != "" {
		return dest == "document" || dest == "iframe"
	}
	for _, entry := range strings.Split(r.Header.Get("Accept"), ",") {
		mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(entry))
		if err != nil || mediaType != "text/html" {
			continue
		}
		if value, ok := params["q"]; ok {
			q, err := strconv.ParseFloat(value, 64)
			if err != nil || !(q > 0 && q <= 1) {
				continue
			}
		}
		return true
	}
	return false
}

func writeBrowserError(w http.ResponseWriter, r *http.Request, code int) bool {
	if !wantsErrorDocument(r) {
		return false
	}
	var body bytes.Buffer
	if err := errorPageTemplate.ExecuteTemplate(&body, "error.html", errorPageFor(code)); err != nil {
		return false
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Add("Vary", "Accept")
	h.Add("Vary", "Sec-Fetch-Dest")
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body.Bytes())
	}
	return true
}

func documentNotFound(w http.ResponseWriter, r *http.Request) {
	if !writeBrowserError(w, r, http.StatusNotFound) {
		http.NotFound(w, r)
	}
}
