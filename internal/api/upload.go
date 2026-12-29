package api

import (
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/valyala/fasthttp"

	"github.com/JohnnyVBut/cascade/internal/tokens"
	"github.com/JohnnyVBut/cascade/internal/users"
)

// maxBackupUpload bounds an uploaded backup; with metrics it easily outgrows
// the 4 MB that every other request is limited to.
const maxBackupUpload = 256 << 20

// AllowLargeBackups raises the body limit and timeouts for backup uploads.
// The server reads the whole body before any handler runs, so the caller is
// checked here from the headers: a stranger keeps the small limit and cannot
// make the server hold hundreds of megabytes.
func AllowLargeBackups(app *fiber.App) {
	app.Server().HeaderReceived = func(h *fasthttp.RequestHeader) fasthttp.RequestConfig {
		path, _, _ := strings.Cut(string(h.RequestURI()), "?")
		if !h.IsPost() || (path != "/api/system/restore" && path != "/api/system/restore/preview") || !mayUpload(h) {
			return fasthttp.RequestConfig{}
		}
		return fasthttp.RequestConfig{
			MaxRequestBodySize: maxBackupUpload,
			ReadTimeout:        10 * time.Minute,
			WriteTimeout:       10 * time.Minute,
		}
	}
}

// mayUpload reports whether the request carries a known session or API token.
// What that caller may do is still decided by AuthMiddleware.
func mayUpload(h *fasthttp.RequestHeader) bool {
	if n, err := users.Count(); err == nil && n == 0 {
		return true
	}
	if id := string(h.Cookie("session_id")); id != "" && authStore != nil {
		if v, err := authStore.Storage.Get(id); err == nil && v != nil {
			return true
		}
	}
	if raw, ok := strings.CutPrefix(string(h.Peek(fiber.HeaderAuthorization)), "Bearer "); ok {
		if userID, err := tokens.VerifyAndTouch(raw); err == nil && userID != "" {
			return true
		}
	}
	return false
}
