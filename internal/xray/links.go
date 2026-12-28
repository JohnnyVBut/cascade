package xray

import (
	"database/sql"
	"errors"
	"fmt"
	"net/netip"
	"strings"

	"github.com/google/uuid"

	"github.com/JohnnyVBut/cascade/internal/db"
)

// Modes of a link: which side opens the connection.
const (
	LinkListen = "listen"
	LinkDial   = "dial"
)

// maxLinks keeps the interface addresses inside one /24.
const maxLinks = 60

// Link is this server's half of a VLESS connection to another server. Who
// connects (Mode) is independent of which way traffic goes (Send, Accept).
type Link struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Enabled    bool   `json:"enabled"`
	Index      int    `json:"index"`
	Mode       string `json:"mode"`
	Address    string `json:"address"` // dial: the remote server
	Port       int    `json:"port"`
	ServerName string `json:"serverName"`
	Dest       string `json:"dest"` // listen: where strangers go
	PrivateKey string `json:"-"`
	PublicKey  string `json:"publicKey"`
	ShortID    string `json:"shortId"`
	// The UUIDs are credentials of the link; they travel only in PeerParams.
	UUIDForward string `json:"-"`
	UUIDReverse string `json:"-"`

	Send            bool     `json:"send"`            // this server routes traffic into the link
	Accept          bool     `json:"accept"`          // the remote may exit through this server
	AllowedNetworks []string `json:"allowedNetworks"` // private networks the remote may reach
}

// Interface is the TUN device of a sending link.
func (l Link) Interface() string { return fmt.Sprintf("vless%d", l.Index) }

// LocalAddress is the interface address with its prefix length.
func (l Link) LocalAddress() string { return fmt.Sprintf("10.255.200.%d/30", 4*(l.Index-1)+1) }

// GatewayAddress is the next hop to give a Cascade gateway on this interface.
func (l Link) GatewayAddress() string { return fmt.Sprintf("10.255.200.%d", 4*(l.Index-1)+2) }

// neverAllowed are destinations a link must not expose under any setting: this
// server's loopback (the admin panel) and link-local (cloud metadata).
var neverAllowed = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
}

// Validate checks a link before it is stored.
func (l Link) Validate() error {
	if strings.TrimSpace(l.Name) == "" || len(l.Name) > 64 {
		return errors.New("name must be 1-64 characters")
	}
	if l.Index < 1 || l.Index > maxLinks {
		return fmt.Errorf("index must be 1-%d", maxLinks)
	}
	switch l.Mode {
	case LinkDial:
		if _, err := netip.ParseAddr(l.Address); err != nil && !serverNameRe.MatchString(l.Address) {
			return errors.New("address must be an IP address or a domain name")
		}
	case LinkListen:
		if l.PrivateKey == "" {
			return errors.New("private key is missing")
		}
		if !validHostPort(l.Dest) {
			return errors.New("dest must be host:port")
		}
	default:
		return errors.New(`mode must be "listen" or "dial"`)
	}
	if !validPort(l.Port) {
		return errors.New("port must be 1-65535")
	}
	if !serverNameRe.MatchString(l.ServerName) {
		return errors.New("serverName must be a domain name")
	}
	if l.PublicKey == "" || !shortIDRe.MatchString(l.ShortID) {
		return errors.New("Reality keys are missing")
	}
	if _, err := uuid.Parse(l.UUIDForward); err != nil {
		return errors.New("forward UUID is invalid")
	}
	if _, err := uuid.Parse(l.UUIDReverse); err != nil {
		return errors.New("reverse UUID is invalid")
	}
	if !l.Send && !l.Accept {
		return errors.New("enable send, accept or both")
	}
	for _, n := range l.AllowedNetworks {
		p, err := netip.ParsePrefix(n)
		if err != nil || !p.Addr().Is4() || p.Bits() < 8 {
			return fmt.Errorf("allowed network %q must be an IPv4 CIDR of /8 or longer", n)
		}
		for _, bad := range neverAllowed {
			if p.Overlaps(bad) {
				return fmt.Errorf("allowed network %q includes %s, which is never exposed", n, bad)
			}
		}
	}
	return nil
}

// NewListener creates the listening half with fresh secrets.
func NewListener(l Link) (Link, error) {
	l.Mode, l.Address = LinkListen, ""
	var err error
	if l.PrivateKey, l.PublicKey, err = newRealityKeys(); err != nil {
		return Link{}, err
	}
	if l.ShortID, err = randomHex(8); err != nil {
		return Link{}, err
	}
	l.UUIDForward, l.UUIDReverse = uuid.NewString(), uuid.NewString()
	if l.Dest == "" {
		l.Dest = "127.0.0.1:443"
	}
	return l, nil
}

// PeerParams is what the other server needs to form the dialing half. It
// contains credentials.
type PeerParams struct {
	Address     string `json:"address"`
	Port        int    `json:"port"`
	ServerName  string `json:"serverName"`
	PublicKey   string `json:"publicKey"`
	ShortID     string `json:"shortId"`
	UUIDForward string `json:"uuidForward"`
	UUIDReverse string `json:"uuidReverse"`
	Send        bool   `json:"send"` // from the dialing server's point of view
	Accept      bool   `json:"accept"`
}

// PeerParams describes the counterpart of a listening link reachable at address.
func (l Link) PeerParams(address string) PeerParams {
	return PeerParams{
		Address: address, Port: l.Port, ServerName: l.ServerName,
		PublicKey: l.PublicKey, ShortID: l.ShortID,
		UUIDForward: l.UUIDForward, UUIDReverse: l.UUIDReverse,
		Send: l.Accept, Accept: l.Send,
	}
}

// NewDialer forms the dialing half from the listener's parameters.
func NewDialer(name string, p PeerParams) Link {
	return Link{
		Name: name, Enabled: true, Mode: LinkDial,
		Address: p.Address, Port: p.Port, ServerName: p.ServerName,
		PublicKey: p.PublicKey, ShortID: p.ShortID,
		UUIDForward: p.UUIDForward, UUIDReverse: p.UUIDReverse,
		Send: p.Send, Accept: p.Accept,
	}
}

const linkColumns = `id, name, enabled, idx, mode, address, port, server_name, dest,
	private_key, public_key, short_id, uuid_forward, uuid_reverse, send, accept, allowed_networks`

// CreateLink assigns an ID and the lowest free index, validates and stores l.
func CreateLink(l Link) (Link, error) {
	links, err := ListLinks()
	if err != nil {
		return Link{}, err
	}
	used := map[int]bool{}
	for _, other := range links {
		used[other.Index] = true
		if l.Mode == LinkListen && other.Mode == LinkListen && other.Port == l.Port {
			return Link{}, fmt.Errorf("port %d is already used by link %q", l.Port, other.Name)
		}
	}
	for l.Index = 1; used[l.Index]; l.Index++ {
	}
	l.ID, l.Name = uuid.NewString(), strings.TrimSpace(l.Name)
	if err := l.Validate(); err != nil {
		return Link{}, err
	}
	if _, err := db.DB().Exec(`INSERT INTO xray_links (`+linkColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		l.ID, l.Name, l.Enabled, l.Index, l.Mode, l.Address, l.Port, l.ServerName, l.Dest,
		l.PrivateKey, l.PublicKey, l.ShortID, l.UUIDForward, l.UUIDReverse, l.Send, l.Accept,
		strings.Join(l.AllowedNetworks, ",")); err != nil {
		return Link{}, fmt.Errorf("xray.CreateLink: %w", err)
	}
	return l, nil
}

// ListLinks returns all links ordered by index.
func ListLinks() ([]Link, error) {
	rows, err := db.DB().Query(`SELECT ` + linkColumns + ` FROM xray_links ORDER BY idx`)
	if err != nil {
		return nil, fmt.Errorf("xray.ListLinks: %w", err)
	}
	defer rows.Close()
	out := []Link{}
	for rows.Next() {
		l, err := scanLink(rows)
		if err != nil {
			return nil, fmt.Errorf("xray.ListLinks: %w", err)
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func scanLink(rows *sql.Rows) (Link, error) {
	var l Link
	var networks string
	err := rows.Scan(&l.ID, &l.Name, &l.Enabled, &l.Index, &l.Mode, &l.Address, &l.Port,
		&l.ServerName, &l.Dest, &l.PrivateKey, &l.PublicKey, &l.ShortID,
		&l.UUIDForward, &l.UUIDReverse, &l.Send, &l.Accept, &networks)
	l.AllowedNetworks = []string{}
	if networks != "" {
		l.AllowedNetworks = strings.Split(networks, ",")
	}
	return l, err
}

// DeleteLink removes a link. It reports an error if the id is unknown.
func DeleteLink(id string) error {
	res, err := db.DB().Exec(`DELETE FROM xray_links WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("xray.DeleteLink: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("link not found")
	}
	return nil
}

// SetLinkEnabled switches a link on or off. It reports an error if the id is unknown.
func SetLinkEnabled(id string, enabled bool) error {
	res, err := db.DB().Exec(`UPDATE xray_links SET enabled = ? WHERE id = ?`, enabled, id)
	if err != nil {
		return fmt.Errorf("xray.SetLinkEnabled: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("link not found")
	}
	return nil
}

// GetLink returns one link.
func GetLink(id string) (Link, error) {
	links, err := ListLinks()
	if err != nil {
		return Link{}, err
	}
	for _, l := range links {
		if l.ID == id {
			return l, nil
		}
	}
	return Link{}, errors.New("link not found")
}
