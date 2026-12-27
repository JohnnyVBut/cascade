package xray

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/JohnnyVBut/cascade/internal/db"
)

// Client is a VLESS user. ID doubles as the Xray "email", which is what
// routing rules and statistics refer to.
type Client struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	UUID    string `json:"uuid"`
	Enabled bool   `json:"enabled"`
}

// CreateClient adds an enabled client with a new UUID.
func CreateClient(name string) (*Client, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return nil, errors.New("name must be 1-64 characters")
	}
	c := &Client{ID: uuid.NewString(), Name: name, UUID: uuid.NewString(), Enabled: true}
	if _, err := db.DB().Exec(
		`INSERT INTO xray_clients (id, name, uuid, enabled) VALUES (?, ?, ?, 1)`,
		c.ID, c.Name, c.UUID,
	); err != nil {
		return nil, fmt.Errorf("xray.CreateClient: %w", err)
	}
	return c, nil
}

// ListClients returns all clients, oldest first.
func ListClients() ([]Client, error) {
	rows, err := db.DB().Query(
		`SELECT id, name, uuid, enabled FROM xray_clients ORDER BY created_at, rowid`)
	if err != nil {
		return nil, fmt.Errorf("xray.ListClients: %w", err)
	}
	defer rows.Close()

	out := []Client{}
	for rows.Next() {
		var c Client
		if err := rows.Scan(&c.ID, &c.Name, &c.UUID, &c.Enabled); err != nil {
			return nil, fmt.Errorf("xray.ListClients: %w", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteClient removes a client. It reports an error if the id is unknown.
func DeleteClient(id string) error {
	res, err := db.DB().Exec(`DELETE FROM xray_clients WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("xray.DeleteClient: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("client not found")
	}
	return nil
}

// Links holds the vless:// share links of a client, one per enabled transport.
type Links struct {
	Reality string `json:"reality,omitempty"`
	XHTTP   string `json:"xhttp,omitempty"`
}

// ShareLinks builds the links clients import (also used for QR codes).
func ShareLinks(s Settings, c Client) Links {
	var l Links
	build := func(port int, q url.Values, suffix string) string {
		u := url.URL{
			Scheme:   "vless",
			User:     url.User(c.UUID),
			Host:     net.JoinHostPort(s.ServerName, strconv.Itoa(port)),
			RawQuery: q.Encode(),
			Fragment: c.Name + suffix,
		}
		return u.String()
	}
	if s.RealityEnabled {
		l.Reality = build(s.RealityPort, url.Values{
			"encryption": {"none"}, "type": {"tcp"}, "flow": {"xtls-rprx-vision"},
			"security": {"reality"}, "sni": {s.ServerName}, "fp": {"chrome"},
			"pbk": {s.PublicKey}, "sid": {s.ShortID},
		}, "-reality")
	}
	if s.XHTTPEnabled {
		// The web server terminates TLS on 443 and proxies the path to Xray.
		l.XHTTP = build(443, url.Values{
			"encryption": {"none"}, "type": {"xhttp"}, "path": {"/" + s.XHTTPPath},
			"mode": {"auto"}, "security": {"tls"}, "sni": {s.ServerName},
			"fp": {"chrome"}, "alpn": {"h2"},
		}, "-xhttp")
	}
	return l
}
