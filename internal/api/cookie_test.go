package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/session"
)

func TestSecureCookiesFollowsTheScheme(t *testing.T) {
	app := fiber.New()
	app.Use(SecureCookies)
	app.Get("/", func(c *fiber.Ctx) error {
		c.Cookie(&fiber.Cookie{Name: "session_id", Value: "abc", HTTPOnly: true, SameSite: "Strict"})
		return c.SendStatus(204)
	})
	for proto, want := range map[string]bool{"https": true, "": false} {
		req := httptest.NewRequest("GET", "/", nil)
		if proto != "" {
			req.Header.Set("X-Forwarded-Proto", proto)
		}
		res, err := app.Test(req)
		if err != nil {
			t.Fatal(err)
		}
		got := res.Header.Values("Set-Cookie")
		if len(got) != 1 {
			t.Fatalf("proto %q: cookies %v", proto, got)
		}
		low := strings.ToLower(got[0])
		if strings.Contains(low, "secure") != want {
			t.Errorf("proto %q: %s", proto, got[0])
		}
		for _, keep := range []string{"session_id=abc", "httponly", "samesite=strict"} {
			if !strings.Contains(low, keep) {
				t.Errorf("proto %q lost %s: %s", proto, keep, got[0])
			}
		}
	}
}

// The session store writes its cookie itself, so check that one too.
func TestSecureCookiesOnSessionCookie(t *testing.T) {
	store := session.New(session.Config{KeyLookup: "cookie:session_id", CookieHTTPOnly: true, CookieSameSite: "Strict"})
	app := fiber.New()
	app.Use(SecureCookies)
	app.Get("/", func(c *fiber.Ctx) error {
		sess, err := store.Get(c)
		if err != nil {
			return err
		}
		sess.Set("authenticated", true)
		return sess.Save()
	})
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	res, err := app.Test(req)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.ToLower(strings.Join(res.Header.Values("Set-Cookie"), "\n"))
	for _, want := range []string{"session_id=", "secure", "httponly", "samesite=strict"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in %q", want, got)
		}
	}
}
