package api

import (
	"encoding/base64"
	"net/http/httptest"
	"testing"

	"github.com/JohnnyVBut/cascade/internal/tokens"
	"github.com/JohnnyVBut/cascade/internal/users"
)

// The whole chain: a password in the header is no longer a way in, and a user
// without the admin role cannot change the server.
func TestAuthChain_PasswordHeaderAndNonAdmin(t *testing.T) {
	ta := newXrayApp(t)
	if _, err := users.Create("boss", "boss-password-1"); err != nil {
		t.Fatal(err)
	}
	plain, err := users.Create("plain", "plain-password-1")
	if err != nil {
		t.Fatal(err)
	}
	_, token, err := tokens.Create(plain.ID, "t")
	if err != nil {
		t.Fatal(err)
	}

	status := func(method, path, auth string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", auth)
		res, err := ta.app.Test(req, -1)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode
	}

	basic := base64.StdEncoding.EncodeToString([]byte("boss:boss-password-1"))
	for _, auth := range []string{"boss:boss-password-1", "Basic " + basic} {
		if got := status("GET", "/api/users/me", auth); got != 401 {
			t.Errorf("password header %q: %d, want 401", auth, got)
		}
	}
	if got := status("GET", "/api/users/me", "Bearer "+token); got != 200 {
		t.Errorf("own account: %d, want 200", got)
	}
	if got := status("PUT", "/api/xray", "Bearer "+token); got != 403 {
		t.Errorf("non-admin write: %d, want 403", got)
	}
}
