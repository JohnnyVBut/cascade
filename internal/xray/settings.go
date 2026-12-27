// Package xray manages the VLESS entry served by an Xray-core process.
//
// Settings and clients live in SQLite; config.json is generated from them and
// is never edited by hand. Design and test-stand findings: plans/xray-entry.md.
package xray

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strconv"

	"github.com/JohnnyVBut/cascade/internal/db"
)

// Settings is the single xray_settings row.
type Settings struct {
	Enabled    bool   `json:"enabled"`
	ServerName string `json:"serverName"` // domain clients connect to (SNI)

	RealityEnabled bool   `json:"realityEnabled"`
	RealityPort    int    `json:"realityPort"`
	RealityDest    string `json:"realityDest"` // where unauthenticated connections go
	PrivateKey     string `json:"-"`           // never leaves the server
	PublicKey      string `json:"publicKey"`
	ShortID        string `json:"shortId"`

	XHTTPEnabled bool   `json:"xhttpEnabled"`
	XHTTPPort    int    `json:"xhttpPort"` // loopback only; the web server proxies to it
	XHTTPPath    string `json:"xhttpPath"` // without the leading slash
}

var (
	serverNameRe = regexp.MustCompile(`^([a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?\.)+[a-zA-Z]{2,63}$`)
	shortIDRe    = regexp.MustCompile(`^([0-9a-f]{2}){1,8}$`)
	xhttpPathRe  = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,64}$`)
)

func defaults() Settings {
	return Settings{
		RealityEnabled: true,
		RealityPort:    8443,
		RealityDest:    "127.0.0.1:443",
		XHTTPPort:      10444,
	}
}

// Validate checks the settings. A disabled entry may be incomplete.
func (s Settings) Validate() error {
	if !s.Enabled {
		return nil
	}
	if !serverNameRe.MatchString(s.ServerName) {
		return errors.New("serverName must be a domain name")
	}
	if !s.RealityEnabled && !s.XHTTPEnabled {
		return errors.New("enable Reality, XHTTP or both")
	}
	if s.RealityEnabled {
		if !validPort(s.RealityPort) {
			return errors.New("realityPort must be 1-65535")
		}
		if !validHostPort(s.RealityDest) {
			return errors.New("realityDest must be host:port")
		}
		if s.PrivateKey == "" || s.PublicKey == "" || !shortIDRe.MatchString(s.ShortID) {
			return errors.New("Reality keys are missing")
		}
	}
	if s.XHTTPEnabled {
		if !validPort(s.XHTTPPort) {
			return errors.New("xhttpPort must be 1-65535")
		}
		if !xhttpPathRe.MatchString(s.XHTTPPath) {
			return errors.New("xhttpPath must be 8-64 characters: letters, digits, - or _")
		}
	}
	if s.RealityEnabled && s.XHTTPEnabled && s.RealityPort == s.XHTTPPort {
		return errors.New("realityPort and xhttpPort must differ")
	}
	return nil
}

func validPort(p int) bool { return p >= 1 && p <= 65535 }

func validHostPort(hostPort string) bool {
	host, port, err := net.SplitHostPort(hostPort)
	n, convErr := strconv.Atoi(port)
	return err == nil && host != "" && convErr == nil && validPort(n)
}

// GetSettings returns the stored settings, or the defaults if none were saved.
func GetSettings() (Settings, error) {
	s := defaults()
	err := db.DB().QueryRow(`
		SELECT enabled, server_name, reality_enabled, reality_port, reality_dest,
		       private_key, public_key, short_id, xhttp_enabled, xhttp_port, xhttp_path
		  FROM xray_settings WHERE id = 1`).Scan(
		&s.Enabled, &s.ServerName, &s.RealityEnabled, &s.RealityPort, &s.RealityDest,
		&s.PrivateKey, &s.PublicKey, &s.ShortID, &s.XHTTPEnabled, &s.XHTTPPort, &s.XHTTPPath)
	if errors.Is(err, sql.ErrNoRows) {
		return defaults(), nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("xray.GetSettings: %w", err)
	}
	return s, nil
}

// SaveSettings generates any missing secrets, validates and stores s.
// It returns the settings as stored.
func SaveSettings(s Settings) (Settings, error) {
	if err := s.fillSecrets(); err != nil {
		return Settings{}, err
	}
	if err := s.Validate(); err != nil {
		return Settings{}, err
	}
	_, err := db.DB().Exec(`
		INSERT OR REPLACE INTO xray_settings
		  (id, enabled, server_name, reality_enabled, reality_port, reality_dest,
		   private_key, public_key, short_id, xhttp_enabled, xhttp_port, xhttp_path)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.Enabled, s.ServerName, s.RealityEnabled, s.RealityPort, s.RealityDest,
		s.PrivateKey, s.PublicKey, s.ShortID, s.XHTTPEnabled, s.XHTTPPort, s.XHTTPPath)
	if err != nil {
		return Settings{}, fmt.Errorf("xray.SaveSettings: %w", err)
	}
	return s, nil
}
