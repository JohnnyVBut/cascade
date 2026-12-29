package api

import (
	"testing"
	"time"
)

func TestUserMayCall(t *testing.T) {
	allowed := []string{
		"GET /api/tunnel-interfaces", "GET /api/tunnel-interfaces/wg10/peers",
		"GET /api/firewall/rules", "GET /api/remotes/", "PATCH /api/users/me",
		"POST /api/tokens", "DELETE /api/session",
	}
	denied := []string{
		"POST /api/firewall/rules", "POST /api/system/backup", "GET /api/system/backups",
		"POST /API/System/Restore", "GET /api/remotes/1/proxy/api/xray",
		"GET /api/diagnostics/tcpdump/stream", "GET /api/tunnel-interfaces/wg10/backup/",
		"GET /api/tunnel-interfaces/wg10/EXPORT", "GET /api/tunnel-interfaces/wg10/peers/x/config",
		"GET /api/tunnel-interfaces/wg10/peers/x/qrcode.svg", "GET /api/xray/links",
		"PUT /api/settings", "DELETE /api/aliases/1",
	}
	check := func(list []string, want bool) {
		for _, c := range list {
			method, path, _ := cut(c)
			if got := userMayCall(method, path); got != want {
				t.Errorf("userMayCall(%s) = %v, want %v", c, got, want)
			}
		}
	}
	check(allowed, true)
	check(denied, false)
}

func cut(s string) (string, string, bool) {
	for i := range s {
		if s[i] == ' ' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func TestRedact(t *testing.T) {
	got := redact(map[string]any{"peers": []any{map[string]any{
		"name": "a", "privateKey": "x", "presharedKey": "y", "oneTimeLink": "z",
	}}}).(map[string]any)
	peer := got["peers"].([]any)[0].(map[string]any)
	if len(peer) != 1 || peer["name"] != "a" {
		t.Errorf("secrets left: %v", peer)
	}
}

func TestAttemptLimit(t *testing.T) {
	l := &attemptLimit{max: 2, window: time.Hour, seen: map[string][]time.Time{}}
	if !l.take("u") || !l.take("u") || l.take("u") {
		t.Error("want two attempts, then refusal")
	}
	if !l.take("other") {
		t.Error("another user has their own count")
	}
	l.reset("u")
	if !l.take("u") {
		t.Error("reset must clear the count")
	}
}
