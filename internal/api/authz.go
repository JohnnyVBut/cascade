// authz.go — what a signed-in user without the admin role may do.
//
// The panel runs as root and its data holds private keys, so an ordinary user
// may only look around and manage their own account. Everything that changes
// the server, or hands out secrets, needs an admin.
package api

import (
	"encoding/json"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// authorize runs after AuthMiddleware has accepted the caller.
func authorize(c *fiber.Ctx) error {
	if callerIsAdmin(c) {
		return c.Next()
	}
	if !userMayCall(c.Method(), c.Path()) {
		return fiber.NewError(fiber.StatusForbidden, "admin only")
	}
	// Errors are rendered by the error handler; only successful bodies are left.
	if err := c.Next(); err != nil {
		return err
	}
	redactSecrets(c)
	return nil
}

// userMayCall is deny-by-default: reading is allowed except where the answer
// is a secret, writing only for the user's own account.
func userMayCall(method, path string) bool {
	// Fiber routes ignore case and a trailing slash, so the check must too.
	path = strings.TrimSuffix(strings.ToLower(path), "/")
	seg := strings.Split(strings.TrimPrefix(path, "/api/"), "/")

	switch seg[0] {
	case "session", "tokens":
		return true
	case "users": // the handlers check admin-or-owner themselves
		return true
	}
	if method != fiber.MethodGet && method != fiber.MethodHead {
		return false
	}
	switch seg[0] {
	case "system", "diagnostics", "xray":
		return false
	case "remotes": // the proxy acts with the remote server's admin token
		return len(seg) == 1
	}
	switch seg[len(seg)-1] {
	case "export", "backup", "export-params", "config", "configuration", "qrcode.svg", "export-json", "peer-params":
		return false
	}
	return true
}

// secretFields never reach a non-admin, wherever they appear in an answer.
var secretFields = map[string]bool{
	"privateKey": true, "presharedKey": true, "preSharedKey": true,
	"oneTimeLink": true,
}

func redactSecrets(c *fiber.Ctx) {
	if !strings.HasPrefix(string(c.Response().Header.ContentType()), fiber.MIMEApplicationJSON) {
		return
	}
	var body any
	if err := json.Unmarshal(c.Response().Body(), &body); err != nil {
		return
	}
	out, err := json.Marshal(redact(body))
	if err != nil {
		return
	}
	c.Response().SetBody(out)
}

func redact(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if secretFields[k] {
				delete(x, k)
				continue
			}
			x[k] = redact(val)
		}
	case []any:
		for i := range x {
			x[i] = redact(x[i])
		}
	}
	return v
}
