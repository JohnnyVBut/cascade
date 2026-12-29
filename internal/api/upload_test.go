package api

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"

	"github.com/JohnnyVBut/cascade/internal/db"
	"github.com/JohnnyVBut/cascade/internal/users"
)

func TestLargeBackupUploadNeedsAKnownCaller(t *testing.T) {
	if err := db.Init(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// The database is shared by the whole test binary: put it back.
	t.Cleanup(func() {
		db.Close()
		if sharedTestDBDir != "" {
			if err := db.Init(sharedTestDBDir); err != nil {
				t.Fatal(err)
			}
		}
	})
	InitAuth("")
	app := fiber.New()
	AllowLargeBackups(app)
	ok := func(c *fiber.Ctx) error { return c.SendStatus(204) }
	app.Post("/api/system/restore", ok)
	app.Post("/api/system/restore/preview", ok)
	app.Post("/api/other", ok)

	big := bytes.Repeat([]byte("x"), 6<<20)
	send := func(path, cookie string) int {
		req := httptest.NewRequest("POST", path, bytes.NewReader(big))
		if cookie != "" {
			req.Header.Set("Cookie", "session_id="+cookie)
		}
		res, err := app.Test(req, -1)
		if err != nil {
			return 413 // app.Test reports the refused body as an error
		}
		return res.StatusCode
	}

	if got := send("/api/system/restore", ""); got != 204 {
		t.Errorf("open mode: %d", got)
	}
	if _, err := users.Create("admin", "test-password-1"); err != nil {
		t.Fatal(err)
	}
	if err := authStore.Storage.Set("known", []byte("x"), 0); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, cookie string
		want         int
	}{
		{"/api/system/restore", "known", 204},
		{"/api/system/restore/preview", "known", 204},
		{"/api/system/restore", "", 413},
		{"/api/system/restore", "made-up", 413},
		{"/api/other", "known", 413},
	} {
		if got := send(c.path, c.cookie); got != c.want {
			t.Errorf("%s cookie %q: %d, want %d", c.path, c.cookie, got, c.want)
		}
	}
}
