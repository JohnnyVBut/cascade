// Package peer manages WireGuard/AmneziaWG peer CRUD, config generation, and QR codes.
//
// Storage: SQLite `peers` table (migration v1 + v6).
//
// Peer model:
//   - client peer: server generated keys, downloadable config + QR code
//   - interconnect peer: manual keys (S2S tunnel), no private key stored server-side
//
// Runtime fields (transferRx/Tx, latestHandshakeAt, runtimeEndpoint) are NOT stored
// in SQLite — they come from periodic polling of `wg/awg show dump` in TunnelInterface.
//
// Key generation:
//
//	wg genkey                 → private key
//	echo <priv> | wg pubkey   → public key
//	wg genpsk                 → pre-shared key
//
// For amneziawg-2.0 use "awg" binary, which accepts the same subcommands.
//
// QR code: SVG generated from config text using rsc.io/qr (pure Go).
// The SVG is rendered cell-by-cell so it scales perfectly at any resolution.
package peer

import (
	"database/sql"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"rsc.io/qr"

	"github.com/JohnnyVBut/cascade/internal/awgparams"
	"github.com/JohnnyVBut/cascade/internal/db"
	"github.com/JohnnyVBut/cascade/internal/util"

	"github.com/JohnnyVBut/cascade/internal/validate"
)

// ── Types ─────────────────────────────────────────────────────────────────────

// Peer holds all persisted and runtime fields for a WireGuard peer.
type Peer struct {
	// Persisted fields (SQLite)
	ID                  string `json:"id"`
	InterfaceID         string `json:"interfaceId"`
	Name                string `json:"name"`
	PublicKey           string `json:"publicKey"`
	PrivateKey          string `json:"privateKey"` // "" for interconnect peers
	PresharedKey        string `json:"presharedKey"`
	Endpoint            string `json:"endpoint"`         // remote endpoint host:port
	AllowedIPs          string `json:"allowedIPs"`       // hub-side routing (e.g. "10.8.0.2/32")
	Address             string `json:"address"`          // tunnel IP with iface mask ("10.8.0.2/24")
	ClientAllowedIPs    string `json:"clientAllowedIPs"` // used in the client config [Peer] section
	PeerType            string `json:"peerType"`         // client | interconnect
	GroupID             string `json:"groupId"`          // client-group alias ID; "" for interconnect peers
	PersistentKeepalive int    `json:"persistentKeepalive"`
	// PersistentKeepaliveV3 is an AWG 3.1+ range override ("lo-hi", e.g.
	// "5-25") for interfaces on amneziawg-3.0 only. "" = not set, falls back
	// to the plain PersistentKeepalive int above. Kept as a separate field
	// (additive) rather than changing PersistentKeepalive's type, so v1/v2
	// peers, the JSON API contract, and existing backup exports are
	// completely unaffected — see plans/awg3-protocol-notes.md.
	PersistentKeepaliveV3 string `json:"persistentKeepaliveV3,omitempty"`
	Enabled               bool   `json:"enabled"`
	CreatedAt             string `json:"createdAt"`
	UpdatedAt             string `json:"updatedAt"`
	ExpiredAt             string `json:"expiredAt"`   // "" = no expiry
	OneTimeLink           string `json:"oneTimeLink"` // "" = no one-time link

	// Bandwidth limits (kbps). 0 = unlimited.
	// Applied via tc HTB (egress/download) + tc police (ingress/upload).
	RateDown int `json:"rateDown"`
	RateUp   int `json:"rateUp"`

	// PreviousGroupId stores the peer's group before the expired-peer policy
	// moved it to the configured expired-peer group. Cleared when the peer's
	// expiry date is extended (re-activated). "" = not moved by policy.
	// omitempty: not shown in API responses when empty (internal field).
	PreviousGroupId string `json:"previousGroupId,omitempty"`

	// Computed from PrivateKey (not stored separately)
	DownloadableConfig bool `json:"downloadableConfig"`

	// Persisted traffic totals (migration v11) — lifetime accumulated bytes.
	// Flushed to SQLite every 60 s and before wg-quick down.
	// Updated each poll tick by TunnelInterface.GetStatus().
	TotalRx int64 `json:"totalRx"`
	TotalTx int64 `json:"totalTx"`

	// Runtime fields — populated by TunnelInterface.GetStatus(), NOT persisted.
	// TransferRx/Tx are the raw kernel counters (reset on wg-quick down).
	// Use TotalRx/TotalTx for lifetime totals displayed in the UI.
	TransferRx        int64   `json:"transferRx"`
	TransferTx        int64   `json:"transferTx"`
	LatestHandshakeAt *string `json:"latestHandshakeAt"`
	RuntimeEndpoint   string  `json:"runtimeEndpoint"`
}

// PeerInput is the create/update request payload.
type PeerInput struct {
	Name                  string `json:"name"`
	PublicKey             string `json:"publicKey"`
	PrivateKey            string `json:"privateKey"`
	PresharedKey          string `json:"presharedKey"`
	Endpoint              string `json:"endpoint"`
	AllowedIPs            string `json:"allowedIPs"`
	Address               string `json:"address"`
	ClientAllowedIPs      string `json:"clientAllowedIPs"`
	PeerType              string `json:"peerType"`
	GroupID               string `json:"groupId"` // client-group alias ID (for client peers)
	PersistentKeepalive   int    `json:"persistentKeepalive"`
	PersistentKeepaliveV3 string `json:"persistentKeepaliveV3"` // AWG 3.1+ range override, "" = unset
	ExpiredAt             string `json:"expiredAt"`             // RFC3339 or YYYY-MM-DD; "" = no expiry
	// Special flags (not stored directly)
	GenerateKeys   bool   `json:"generateKeys"`   // server generates wg key pair + PSK
	AutoAllocateIP bool   `json:"autoAllocateIP"` // caller sets AllowedIPs before passing here
	CreatedAt      string `json:"createdAt"`      // if non-empty, overrides the auto-generated timestamp (e.g. backup import)

	// AutoGeneratePSK opts an interconnect peer into TunnelInterface.AddPeer's
	// PSK auto-generation when PresharedKey is empty. Server-internal decision,
	// not exposed to API clients (json:"-"): set true for every Cascade-authored
	// S2S interconnect peer — internal/api/peers.go's importPeerJSON (JSON-paste
	// import) and createPeer (manual "Add Peer", peerType=interconnect, which
	// has no PSK field in its UI) — since in both cases the generated PSK has a
	// real chance to reach the other side (via export-json). Must stay false
	// for third-party WireGuard .conf imports (tunnel.ImportConf) — see issue
	// #102: auto-generating a PSK the remote server never learns about silently
	// breaks the handshake. Ignored for non-interconnect peers.
	AutoGeneratePSK bool `json:"-"`
}

// PeerUpdate contains the fields that can be changed via PATCH.
// nil pointer = do not update that field.
type PeerUpdate struct {
	Name                  *string `json:"name"`
	Endpoint              *string `json:"endpoint"`
	AllowedIPs            *string `json:"allowedIPs"`
	ClientAllowedIPs      *string `json:"clientAllowedIPs"`
	PersistentKeepalive   *int    `json:"persistentKeepalive"`
	PersistentKeepaliveV3 *string `json:"persistentKeepaliveV3"`
	Enabled               *bool   `json:"enabled"`
	ExpiredAt             *string `json:"expiredAt"`
	OneTimeLink           *string `json:"oneTimeLink"`
	RateDown              *int    `json:"rateDown"`
	RateUp                *int    `json:"rateUp"`
	GroupID               *string `json:"groupId"`         // client-group alias ID
	PreviousGroupId       *string `json:"previousGroupId"` // set internally by expiry policy; not exposed via API
}

// InterfaceData carries the interface fields needed for config/QR generation.
// Defined here to avoid a circular import (tunnel → peer, peer ↛ tunnel).
type InterfaceData struct {
	ID                      string
	Name                    string
	Protocol                string // "wireguard-1.0", "amneziawg-2.0", or "amneziawg-3.0"
	PublicKey               string
	Address                 string // CIDR e.g. "10.8.0.1/24"
	ListenPort              int
	DNS                     string // for client [Interface] section
	DefaultClientAllowedIPs string
	Host                    string        // WG_HOST env (used in Endpoint line of client config)
	Settings                *AWG2Settings // nil for WireGuard 1.0
	MTU                     int           // 0 = omit MTU line; >0 = write "MTU = N"
}

// AWG2Settings holds AmneziaWG 2.0 obfuscation parameters for config
// generation, plus the optional AWG 3.0 Transport Protection fields (empty
// string = not set — interface stays AWG 2.0-only). See
// internal/awgparams.Params and plans/awg3-protocol-notes.md.
type AWG2Settings struct {
	Jc   int    `json:"jc"`
	Jmin int    `json:"jmin"`
	Jmax int    `json:"jmax"`
	S1   int    `json:"s1"`
	S2   int    `json:"s2"`
	S3   int    `json:"s3"`
	S4   int    `json:"s4"`
	H1   string `json:"h1"`
	H2   string `json:"h2"`
	H3   string `json:"h3"`
	H4   string `json:"h4"`
	I1   string `json:"i1"`
	I2   string `json:"i2"`
	I3   string `json:"i3"`
	I4   string `json:"i4"`
	I5   string `json:"i5"`

	HeaderProtectionKey    string `json:"headerProtectionKey,omitempty"`
	ContentPaddingAddition string `json:"contentPaddingAddition,omitempty"`
	RekeyAfterTime         string `json:"rekeyAfterTime,omitempty"`
	RekeyTimeout           string `json:"rekeyTimeout,omitempty"`
	RejectAfterTime        string `json:"rejectAfterTime,omitempty"`
	KeepaliveTimeout       string `json:"keepaliveTimeout,omitempty"`
	MaxHandshakeAttempts   string `json:"maxHandshakeAttempts,omitempty"`

	// amneziawg-go 3.1+ static flags — "on"/"off"/"" (empty = unset, treated
	// as "off" at config-render time, same as an interface that predates
	// this field existing).
	RandomTrailers string `json:"randomTrailers,omitempty"`
	DisableCookies string `json:"disableCookies,omitempty"`
}

// HasAWG3Fields reports whether any AWG 3.0 Transport Protection field is
// set — used to reject these fields on a non-"amneziawg-3.0" interface
// (mirrors settings.Template.hasAWG3Fields for the same reason: templates).
// RandomTrailers/DisableCookies only count when "on" — "off" is functionally
// identical to unset, so treating it as a marker would reject an interface
// for a value that has no actual effect.
func (a *AWG2Settings) HasAWG3Fields() bool {
	if a == nil {
		return false
	}
	return a.HeaderProtectionKey != "" || a.ContentPaddingAddition != "" ||
		a.RekeyAfterTime != "" || a.RekeyTimeout != "" || a.RejectAfterTime != "" ||
		a.KeepaliveTimeout != "" || a.MaxHandshakeAttempts != "" ||
		a.RandomTrailers == "on" || a.DisableCookies == "on"
}

// ── CRUD ──────────────────────────────────────────────────────────────────────

// GetPeers returns all peers for an interface ordered by created_at.
func GetPeers(interfaceID string) ([]Peer, error) {
	rows, err := db.DB().Query(`
		SELECT id, interface_id, name, public_key, private_key, preshared_key,
		       endpoint, allowed_ips, address, client_allowed_ips,
		       peer_type, group_id, persistent_keepalive, persistent_keepalive_v3, enabled,
		       created_at, updated_at, expired_at, one_time_link,
		       total_rx, total_tx, rate_down, rate_up, previous_group_id,
		       latest_handshake_at
		FROM peers
		WHERE interface_id = ?
		ORDER BY created_at
	`, interfaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Peer
	for rows.Next() {
		p, err := scanPeer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetPeer returns a single peer by ID, or nil if not found.
func GetPeer(id string) (*Peer, error) {
	row := db.DB().QueryRow(`
		SELECT id, interface_id, name, public_key, private_key, preshared_key,
		       endpoint, allowed_ips, address, client_allowed_ips,
		       peer_type, group_id, persistent_keepalive, persistent_keepalive_v3, enabled,
		       created_at, updated_at, expired_at, one_time_link,
		       total_rx, total_tx, rate_down, rate_up, previous_group_id,
		       latest_handshake_at
		FROM peers WHERE id = ?
	`, id)
	p, err := scanPeerRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

// CreatePeer inserts a new peer. Key generation and IP allocation must be done
// by the caller (TunnelInterface) before calling CreatePeer.
func CreatePeer(interfaceID string, inp PeerInput) (*Peer, error) {
	if err := validatePeerInput(inp); err != nil {
		return nil, err
	}

	now := time.Now().UTC().Format(time.RFC3339)
	createdAt := now
	if inp.CreatedAt != "" {
		createdAt = inp.CreatedAt // preserve original timestamp (e.g. backup import)
	}
	p := Peer{
		ID:                  uuid.New().String(),
		InterfaceID:         interfaceID,
		Name:                strings.TrimSpace(inp.Name),
		PublicKey:           strings.TrimSpace(inp.PublicKey),
		PrivateKey:          strings.TrimSpace(inp.PrivateKey),
		PresharedKey:        strings.TrimSpace(inp.PresharedKey),
		Endpoint:            strings.TrimSpace(inp.Endpoint),
		AllowedIPs:          strings.TrimSpace(inp.AllowedIPs),
		Address:             strings.TrimSpace(inp.Address),
		ClientAllowedIPs:    inp.ClientAllowedIPs,
		PeerType:            strOr(inp.PeerType, "client"),
		GroupID:             inp.GroupID,
		PersistentKeepalive:   intOr(inp.PersistentKeepalive, 25),
		PersistentKeepaliveV3: strings.TrimSpace(inp.PersistentKeepaliveV3),
		Enabled:               true,
		CreatedAt:           createdAt,
		UpdatedAt:           now,
		ExpiredAt:           normaliseExpiredAt(inp.ExpiredAt),
	}
	p.DownloadableConfig = p.PrivateKey != ""

	if err := insertPeer(p); err != nil {
		return nil, err
	}

	log.Printf("peer: created %q (%s) for interface %s", p.Name, p.ID, interfaceID)
	return &p, nil
}

// UpdatePeer applies non-nil fields from upd to the peer and persists.
// Returns the updated peer. Fields not in upd are unchanged.
func UpdatePeer(id string, upd PeerUpdate) (*Peer, error) {
	p, err := GetPeer(id)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return nil, fmt.Errorf("peer not found")
	}

	if upd.Name != nil {
		p.Name = strings.TrimSpace(*upd.Name)
	}
	if upd.Endpoint != nil {
		p.Endpoint = strings.TrimSpace(*upd.Endpoint)
	}
	if upd.AllowedIPs != nil {
		p.AllowedIPs = strings.TrimSpace(*upd.AllowedIPs)
	}
	if upd.ClientAllowedIPs != nil {
		p.ClientAllowedIPs = *upd.ClientAllowedIPs
	}
	if upd.PersistentKeepalive != nil {
		p.PersistentKeepalive = *upd.PersistentKeepalive
	}
	if upd.PersistentKeepaliveV3 != nil {
		p.PersistentKeepaliveV3 = strings.TrimSpace(*upd.PersistentKeepaliveV3)
	}
	if upd.Enabled != nil {
		p.Enabled = *upd.Enabled
	}
	if upd.ExpiredAt != nil {
		// H3: validate the incoming date — return an error if non-empty but unparseable.
		if *upd.ExpiredAt != "" {
			normed := normaliseExpiredAt(*upd.ExpiredAt)
			if normed == "" {
				return nil, fmt.Errorf("invalid expiredAt value %q: expected RFC3339 or YYYY-MM-DD", *upd.ExpiredAt)
			}
			p.ExpiredAt = normed
		} else {
			p.ExpiredAt = ""
		}
	}
	if upd.OneTimeLink != nil {
		p.OneTimeLink = *upd.OneTimeLink
	}
	if upd.RateDown != nil {
		if *upd.RateDown < 0 {
			*upd.RateDown = 0
		}
		p.RateDown = *upd.RateDown
	}
	if upd.RateUp != nil {
		if *upd.RateUp < 0 {
			*upd.RateUp = 0
		}
		p.RateUp = *upd.RateUp
	}
	if upd.GroupID != nil {
		p.GroupID = *upd.GroupID
	}
	if upd.PreviousGroupId != nil {
		p.PreviousGroupId = *upd.PreviousGroupId
	}

	// Renewal logic — runs AFTER all upd.* fields are applied so that the
	// restore can override whatever rateDown/rateUp/groupId the caller sent.
	// Triggered when expiredAt was updated and the new value is in the future.
	if upd.ExpiredAt != nil && p.ExpiredAt != "" {
		if t, err := time.Parse(time.RFC3339, p.ExpiredAt); err == nil && time.Now().UTC().Before(t) {
			// Re-enable if disabled (policy=disable scenario).
			if upd.Enabled == nil && !p.Enabled {
				p.Enabled = true
			}
			// Restore group and rate limits if the restrict policy was applied.
			// PreviousGroupId is the "policy ran" marker set by applyRestrictPolicy.
			// Override any rateDown/rateUp the caller sent — renewal always clears them.
			if p.PreviousGroupId != "" {
				p.GroupID = p.PreviousGroupId
				p.PreviousGroupId = ""
				p.RateDown = 0
				p.RateUp = 0
			}
		}
	}

	p.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	if err := updatePeer(*p); err != nil {
		return nil, err
	}
	return p, nil
}

// DeletePeer removes a peer from SQLite.
func DeletePeer(id string) error {
	p, err := GetPeer(id)
	if err != nil {
		return err
	}
	if p == nil {
		return fmt.Errorf("peer not found")
	}
	if _, err := db.DB().Exec(`DELETE FROM peers WHERE id = ?`, id); err != nil {
		return err
	}
	log.Printf("peer: deleted %q (%s)", p.Name, id)
	return nil
}

// ── Traffic accumulation ──────────────────────────────────────────────────────

// SaveHandshake persists the latest handshake timestamp for a peer.
// Called by TunnelInterface.GetStatus() when handshake time changes.
func SaveHandshake(peerID, handshakeAt string) error {
	_, err := db.DB().Exec(
		`UPDATE peers SET latest_handshake_at = ? WHERE id = ?`,
		handshakeAt, peerID,
	)
	return err
}

// SavePrivateKey persists a private key recovered from an imported client .conf
// file. Used to restore QR/config download capability for peers that were
// created without a server-side private key (e.g. imported from another server).
func SavePrivateKey(peerID, privateKey string) error {
	_, err := db.DB().Exec(
		`UPDATE peers SET private_key = ?, updated_at = ? WHERE id = ?`,
		privateKey, time.Now().UTC().Format(time.RFC3339), peerID,
	)
	return err
}

// SaveTrafficTotals persists lifetime accumulated RX/TX bytes for a peer.
// Called by TunnelInterface.FlushTrafficTotals() every 60 s and before wg-quick down.
// UPDATE on a non-existent peer is a no-op (returns nil) — safe after peer deletion.
func SaveTrafficTotals(peerID string, totalRx, totalTx int64) error {
	_, err := db.DB().Exec(
		`UPDATE peers SET total_rx = ?, total_tx = ? WHERE id = ?`,
		totalRx, totalTx, peerID,
	)
	return err
}

// ── Key generation ────────────────────────────────────────────────────────────

// GeneratedKeys holds a freshly generated WireGuard key triplet.
type GeneratedKeys struct {
	PrivateKey   string
	PublicKey    string
	PresharedKey string
}

// GeneratePSK runs wg/awg genpsk and returns a fresh pre-shared key.
// bin is "wg" for WireGuard 1.0 and "awg" for AmneziaWG 2.0.
func GeneratePSK(bin string) (string, error) {
	if bin == "" {
		bin = "wg"
	}
	psk, err := util.ExecDefault(bin + " genpsk")
	if err != nil {
		return "", fmt.Errorf("genpsk: %w", err)
	}
	return strings.TrimSpace(psk), nil
}

// GenerateKeys runs wg/awg genkey + pubkey + genpsk.
// bin is "wg" for WireGuard 1.0 and "awg" for AmneziaWG 2.0.
func GenerateKeys(bin string) (GeneratedKeys, error) {
	if bin == "" {
		bin = "wg"
	}

	priv, err := util.ExecDefault(bin + " genkey")
	if err != nil {
		return GeneratedKeys{}, fmt.Errorf("genkey: %w", err)
	}
	priv = strings.TrimSpace(priv)

	// Pass private key via stdin substitute: echo <priv> | wg pubkey
	// ExecDefault logs the command — mask private key in the log.
	pubCmd := fmt.Sprintf("echo %s | %s pubkey", priv, bin)
	pub, err := util.Exec(pubCmd, util.DefaultTimeout, false) // log=false: hides private key
	if err != nil {
		return GeneratedKeys{}, fmt.Errorf("pubkey: %w", err)
	}
	pub = strings.TrimSpace(pub)

	psk, err := util.ExecDefault(bin + " genpsk")
	if err != nil {
		return GeneratedKeys{}, fmt.Errorf("genpsk: %w", err)
	}
	psk = strings.TrimSpace(psk)

	return GeneratedKeys{PrivateKey: priv, PublicKey: pub, PresharedKey: psk}, nil
}

// wgKeyPattern matches a valid WireGuard base64 key: 43 base64 chars + '='.
// Used to reject anything that isn't a well-formed key before it is ever
// interpolated into a shell command (DerivePublicKey shells out via bash -c).
var wgKeyPattern = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=$`)

// DerivePublicKey derives the public key from an existing private key using
// the given WireGuard binary (wg or awg). Used when importing a .conf file
// where the private key is already known.
//
// privateKey may originate from an untrusted source (e.g. a user-uploaded
// .conf file) and is interpolated into a shell command below — it MUST be
// validated as a well-formed base64 key first to prevent shell injection.
func DerivePublicKey(bin, privateKey string) (string, error) {
	if bin == "" {
		bin = "wg"
	}
	if !wgKeyPattern.MatchString(privateKey) {
		return "", fmt.Errorf("invalid private key format")
	}
	pubCmd := fmt.Sprintf("echo %s | %s pubkey", privateKey, bin)
	pub, err := util.Exec(pubCmd, util.DefaultTimeout, false) // log=false: hides private key
	if err != nil {
		return "", fmt.Errorf("derive pubkey: %w", err)
	}
	return strings.TrimSpace(pub), nil
}

// ── Config generation ─────────────────────────────────────────────────────────

// ToWgConfig returns the [Peer] section for the hub-side wg-quick config.
// Returns "" for disabled peers — they are excluded from the kernel config.
// protocol gates the AWG 3.1+ PersistentKeepaliveV3 range override — it only
// applies on amneziawg-3.0; pass "" (or any other value) to always use the
// plain PersistentKeepalive int.
func (p *Peer) ToWgConfig(protocol string) string {
	if !p.Enabled {
		return ""
	}
	// Rows written before the checks existed, or restored from a backup.
	q := *p
	validate.OneLineStrings(&q)
	p = &q

	var sb strings.Builder
	fmt.Fprintf(&sb, "\n[Peer]\n# %s\n", p.Name)
	fmt.Fprintf(&sb, "PublicKey = %s\n", p.PublicKey)

	if p.PresharedKey != "" {
		fmt.Fprintf(&sb, "PresharedKey = %s\n", p.PresharedKey)
	}

	fmt.Fprintf(&sb, "AllowedIPs = %s\n", p.AllowedIPs)

	if p.Endpoint != "" {
		fmt.Fprintf(&sb, "Endpoint = %s\n", p.Endpoint)
	}

	if protocol == awgparams.ProtocolAmneziaWG3 && p.PersistentKeepaliveV3 != "" {
		fmt.Fprintf(&sb, "PersistentKeepalive = %s\n", p.PersistentKeepaliveV3)
	} else if p.PersistentKeepalive > 0 {
		fmt.Fprintf(&sb, "PersistentKeepalive = %d\n", p.PersistentKeepalive)
	}

	return sb.String()
}

// GenerateRemoteConfig produces the full client config (when PrivateKey is known)
// or an instructional template (when peer was added manually without server-side key gen).
func (p *Peer) GenerateRemoteConfig(iface InterfaceData) string {
	if p.PrivateKey != "" {
		return p.generateCompleteConfig(iface)
	}
	return p.generateTemplateConfig(iface)
}

// generateCompleteConfig produces a minimal ready-to-use config suitable for QR codes.
// Keeps comment noise low — QR codes have limited capacity.
func (p *Peer) generateCompleteConfig(iface InterfaceData) string {
	// The client runs this file: nothing in it may start a line of its own.
	q := *p
	validate.OneLineStrings(&q)
	p = &q
	validate.OneLineStrings(&iface)
	if iface.Settings != nil {
		s := *iface.Settings
		validate.OneLineStrings(&s)
		iface.Settings = &s
	}

	var sb strings.Builder

	sb.WriteString("[Interface]\n")
	fmt.Fprintf(&sb, "PrivateKey = %s\n", p.PrivateKey)

	// Address: use stored address, or derive from AllowedIPs mask (not iface mask).
	// Client peers have AllowedIPs=/32, so Address gets /32 — matches UI display.
	if p.Address != "" {
		fmt.Fprintf(&sb, "Address = %s\n", p.Address)
	} else if p.AllowedIPs != "" {
		firstCIDR := strings.TrimSpace(strings.Split(p.AllowedIPs, ",")[0])
		peerIP := strings.SplitN(firstCIDR, "/", 2)[0]
		mask := "32"
		if parts := strings.SplitN(firstCIDR, "/", 2); len(parts) == 2 {
			mask = parts[1]
		}
		if peerIP != "" && peerIP != "0.0.0.0" {
			fmt.Fprintf(&sb, "Address = %s/%s\n", peerIP, mask)
		}
	}

	dns := iface.DNS
	if dns == "" {
		dns = "1.1.1.1, 8.8.8.8"
	}
	fmt.Fprintf(&sb, "DNS = %s\n", dns)

	if iface.MTU > 0 {
		fmt.Fprintf(&sb, "MTU = %d\n", iface.MTU)
	}

	// AmneziaWG obfuscation parameters (must match exactly on both sides).
	if awgparams.IsAmneziaWG(iface.Protocol) && iface.Settings != nil {
		s := iface.Settings
		fmt.Fprintf(&sb, "Jc = %d\n", s.Jc)
		fmt.Fprintf(&sb, "Jmin = %d\n", s.Jmin)
		fmt.Fprintf(&sb, "Jmax = %d\n", s.Jmax)
		fmt.Fprintf(&sb, "S1 = %d\n", s.S1)
		fmt.Fprintf(&sb, "S2 = %d\n", s.S2)
		fmt.Fprintf(&sb, "S3 = %d\n", s.S3)
		fmt.Fprintf(&sb, "S4 = %d\n", s.S4)
		fmt.Fprintf(&sb, "H1 = %s\n", s.H1)
		fmt.Fprintf(&sb, "H2 = %s\n", s.H2)
		fmt.Fprintf(&sb, "H3 = %s\n", s.H3)
		fmt.Fprintf(&sb, "H4 = %s\n", s.H4)
		if s.I1 != "" {
			fmt.Fprintf(&sb, "I1 = %s\n", s.I1)
		}
		if s.I2 != "" {
			fmt.Fprintf(&sb, "I2 = %s\n", s.I2)
		}
		if s.I3 != "" {
			fmt.Fprintf(&sb, "I3 = %s\n", s.I3)
		}
		if s.I4 != "" {
			fmt.Fprintf(&sb, "I4 = %s\n", s.I4)
		}
		if s.I5 != "" {
			fmt.Fprintf(&sb, "I5 = %s\n", s.I5)
		}
		// AWG 3.0 Transport Protection — HeaderProtectionKey in particular
		// MUST match the server or handshakes are silently dropped, since
		// the server unwraps headers using this key before any WG parsing.
		if iface.Protocol == awgparams.ProtocolAmneziaWG3 {
			writeAWG3Fields(&sb, s)
		}
	}

	sb.WriteString("\n[Peer]\n")
	fmt.Fprintf(&sb, "PublicKey = %s\n", iface.PublicKey)

	if p.PresharedKey != "" {
		fmt.Fprintf(&sb, "PresharedKey = %s\n", p.PresharedKey)
	}

	if iface.Host != "" {
		fmt.Fprintf(&sb, "Endpoint = %s:%d\n", iface.Host, iface.ListenPort)
	}

	clientAllowedIPs := p.ClientAllowedIPs
	if clientAllowedIPs == "" {
		clientAllowedIPs = iface.DefaultClientAllowedIPs
	}
	if clientAllowedIPs == "" {
		clientAllowedIPs = "0.0.0.0/0, ::/0"
	}
	fmt.Fprintf(&sb, "AllowedIPs = %s\n", clientAllowedIPs)
	if iface.Protocol == awgparams.ProtocolAmneziaWG3 && p.PersistentKeepaliveV3 != "" {
		fmt.Fprintf(&sb, "PersistentKeepalive = %s\n", p.PersistentKeepaliveV3)
	} else {
		fmt.Fprintf(&sb, "PersistentKeepalive = %d\n", p.PersistentKeepalive)
	}

	return sb.String()
}

// generateTemplateConfig produces an instructional config for manually-configured peers.
func (p *Peer) generateTemplateConfig(iface InterfaceData) string {
	proto := "WireGuard 1.0"
	bin := "wg-quick"
	if iface.Protocol == awgparams.ProtocolAmneziaWG3 {
		proto = "AmneziaWG 3.0"
		bin = "awg-quick"
	} else if awgparams.IsAmneziaWG(iface.Protocol) {
		proto = "AmneziaWG 2.0"
		bin = "awg-quick"
	}

	var sb strings.Builder
	sb.WriteString("# ═══════════════════════════════════════════════════════════════\n")
	fmt.Fprintf(&sb, "# Remote Configuration for: %s\n", p.Name)
	fmt.Fprintf(&sb, "# Connect to: %s\n", iface.Name)
	fmt.Fprintf(&sb, "# Protocol: %s\n", proto)
	sb.WriteString("# ═══════════════════════════════════════════════════════════════\n\n")

	sb.WriteString("[Interface]\n")
	sb.WriteString("# IMPORTANT: Generate your own private key on remote side:\n")
	sb.WriteString("#   wg genkey > privatekey\n")
	sb.WriteString("#   cat privatekey | wg pubkey > publickey\n")
	sb.WriteString("# Then replace YOUR_PRIVATE_KEY with content of privatekey\n")
	sb.WriteString("PrivateKey = YOUR_PRIVATE_KEY\n\n")
	sb.WriteString("# Listen port (choose any free UDP port)\n")
	sb.WriteString("ListenPort = 51820\n\n")

	if p.Address != "" {
		fmt.Fprintf(&sb, "Address = %s\n", p.Address)
	} else if p.AllowedIPs != "" {
		firstCIDR := strings.TrimSpace(strings.Split(p.AllowedIPs, ",")[0])
		peerIP := strings.SplitN(firstCIDR, "/", 2)[0]
		mask := "32"
		if parts := strings.SplitN(firstCIDR, "/", 2); len(parts) == 2 {
			mask = parts[1]
		}
		if peerIP != "" && peerIP != "0.0.0.0" {
			fmt.Fprintf(&sb, "Address = %s/%s\n", peerIP, mask)
		}
	}

	dns := iface.DNS
	if dns == "" {
		dns = "1.1.1.1, 8.8.8.8"
	}
	fmt.Fprintf(&sb, "DNS = %s\n\n", dns)

	if awgparams.IsAmneziaWG(iface.Protocol) && iface.Settings != nil {
		s := iface.Settings
		fmt.Fprintf(&sb, "# %s Parameters (MUST match EXACTLY on both sides!)\n", proto)
		fmt.Fprintf(&sb, "Jc = %d\nJmin = %d\nJmax = %d\n", s.Jc, s.Jmin, s.Jmax)
		fmt.Fprintf(&sb, "S1 = %d\nS2 = %d\nS3 = %d\nS4 = %d\n", s.S1, s.S2, s.S3, s.S4)
		fmt.Fprintf(&sb, "H1 = %s\nH2 = %s\nH3 = %s\nH4 = %s\n", s.H1, s.H2, s.H3, s.H4)
		if s.I1 != "" {
			fmt.Fprintf(&sb, "I1 = %s\n", s.I1)
		}
		if s.I2 != "" {
			fmt.Fprintf(&sb, "I2 = %s\n", s.I2)
		}
		if s.I3 != "" {
			fmt.Fprintf(&sb, "I3 = %s\n", s.I3)
		}
		if s.I4 != "" {
			fmt.Fprintf(&sb, "I4 = %s\n", s.I4)
		}
		if s.I5 != "" {
			fmt.Fprintf(&sb, "I5 = %s\n", s.I5)
		}
		if iface.Protocol == awgparams.ProtocolAmneziaWG3 {
			writeAWG3Fields(&sb, s)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("[Peer]\n")
	fmt.Fprintf(&sb, "PublicKey = %s\n\n", iface.PublicKey)

	host := iface.Host
	if host == "" {
		host = "YOUR_HUB_PUBLIC_IP"
	}
	fmt.Fprintf(&sb, "Endpoint = %s:%d\n", host, iface.ListenPort)

	clientAllowedIPs := p.ClientAllowedIPs
	if clientAllowedIPs == "" {
		clientAllowedIPs = iface.DefaultClientAllowedIPs
	}
	if clientAllowedIPs == "" {
		clientAllowedIPs = "0.0.0.0/0, ::/0"
	}
	fmt.Fprintf(&sb, "AllowedIPs = %s\n", clientAllowedIPs)
	if iface.Protocol == awgparams.ProtocolAmneziaWG3 && p.PersistentKeepaliveV3 != "" {
		fmt.Fprintf(&sb, "PersistentKeepalive = %s\n\n", p.PersistentKeepaliveV3)
	} else {
		fmt.Fprintf(&sb, "PersistentKeepalive = %d\n\n", p.PersistentKeepalive)
	}

	sb.WriteString("# ═══════════════════════════════════════════════════════════════\n")
	sb.WriteString("# 1. Generate keys: wg genkey | tee privatekey | wg pubkey > publickey\n")
	sb.WriteString("# 2. Replace YOUR_PRIVATE_KEY above\n")
	sb.WriteString("# 3. Add your public key to hub peer configuration\n")
	fmt.Fprintf(&sb, "# 4. Run: %s up wg0\n", bin)
	sb.WriteString("# ═══════════════════════════════════════════════════════════════\n")

	return sb.String()
}

// writeAWG3Fields appends AWG 3.0 Transport Protection fields to a client
// [Interface] block. HeaderProtectionKey in particular must match the
// server exactly — the server unwraps headers with this key before any
// WireGuard handshake parsing happens, so an omitted/mismatched key causes
// handshakes to be silently dropped rather than fail with a visible error.
//
// Field names/format must stay in sync with internal/tunnel/interface.go's
// writeAWG3Fields (same name, separate function — internal/peer cannot
// import internal/tunnel, which already imports internal/peer).
func writeAWG3Fields(sb *strings.Builder, s *AWG2Settings) {
	if s.HeaderProtectionKey != "" {
		fmt.Fprintf(sb, "HeaderProtectionKey = %s\n", s.HeaderProtectionKey)
	}
	if s.ContentPaddingAddition != "" {
		fmt.Fprintf(sb, "ContentPaddingAddition = %s\n", s.ContentPaddingAddition)
	}
	if s.RekeyAfterTime != "" {
		fmt.Fprintf(sb, "RekeyAfterTime = %s\n", s.RekeyAfterTime)
	}
	if s.RekeyTimeout != "" {
		fmt.Fprintf(sb, "RekeyTimeout = %s\n", s.RekeyTimeout)
	}
	if s.RejectAfterTime != "" {
		fmt.Fprintf(sb, "RejectAfterTime = %s\n", s.RejectAfterTime)
	}
	if s.KeepaliveTimeout != "" {
		fmt.Fprintf(sb, "KeepaliveTimeout = %s\n", s.KeepaliveTimeout)
	}
	if s.MaxHandshakeAttempts != "" {
		fmt.Fprintf(sb, "MaxHandshakeAttempts = %s\n", s.MaxHandshakeAttempts)
	}
	// RandomTrailers/DisableCookies: amneziawg-go defaults both to off when
	// absent, so an empty/unset field renders as the explicit "off" —
	// written unconditionally either way so the field is always present in
	// the client config. Keep in sync with the server-side writeAWG3Fields
	// above (internal/tunnel/interface.go).
	fmt.Fprintf(sb, "RandomTrailers = %s\n", onOffOrDefault(s.RandomTrailers))
	fmt.Fprintf(sb, "DisableCookies = %s\n", onOffOrDefault(s.DisableCookies))
}

// onOffOrDefault normalizes a possibly-empty (legacy/never-set) AWG3 static
// flag to its explicit "on"/"off" wire value, defaulting to "off".
func onOffOrDefault(v string) string {
	if v == "on" {
		return "on"
	}
	return "off"
}

// ── QR code ───────────────────────────────────────────────────────────────────

// GenerateQRSVG encodes content as a QR code and returns an SVG string.
// Uses rsc.io/qr (pure Go) for encoding; renders cells as <rect> elements.
// The SVG uses a fixed cell size of 5px with 4-cell quiet zone padding.
func GenerateQRSVG(content string) (string, error) {
	code, err := qr.Encode(content, qr.Q)
	if err != nil {
		return "", fmt.Errorf("qr encode: %w", err)
	}

	const cellSize = 5
	const padding = 4 // cells (QR spec requires ≥4-module quiet zone)

	size := code.Size
	total := (size + padding*2) * cellSize

	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d">`,
		total, total, total, total)
	// White background (quiet zone).
	fmt.Fprintf(&sb, `<rect width="%d" height="%d" fill="white"/>`, total, total)

	// Render each black module as a filled rectangle.
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			if code.Black(x, y) {
				px := (x + padding) * cellSize
				py := (y + padding) * cellSize
				fmt.Fprintf(&sb, `<rect x="%d" y="%d" width="%d" height="%d" fill="black"/>`,
					px, py, cellSize, cellSize)
			}
		}
	}

	sb.WriteString(`</svg>`)
	return sb.String(), nil
}

// ── Private: DB helpers ───────────────────────────────────────────────────────

type peerScanner interface {
	Scan(dest ...any) error
}

func scanPeer(rows *sql.Rows) (Peer, error) {
	p, err := scanPeerRow(rows)
	if err != nil {
		return Peer{}, err
	}
	return *p, nil
}

func scanPeerRow(s peerScanner) (*Peer, error) {
	var p Peer
	var enabled int

	var latestHandshakeAt string
	var pklv3 sql.NullString
	err := s.Scan(
		&p.ID, &p.InterfaceID, &p.Name, &p.PublicKey, &p.PrivateKey, &p.PresharedKey,
		&p.Endpoint, &p.AllowedIPs, &p.Address, &p.ClientAllowedIPs,
		&p.PeerType, &p.GroupID, &p.PersistentKeepalive, &pklv3, &enabled,
		&p.CreatedAt, &p.UpdatedAt, &p.ExpiredAt, &p.OneTimeLink,
		&p.TotalRx, &p.TotalTx,
		&p.RateDown, &p.RateUp,
		&p.PreviousGroupId,
		&latestHandshakeAt,
	)
	if latestHandshakeAt != "" {
		p.LatestHandshakeAt = &latestHandshakeAt
	}
	if err != nil {
		return nil, err
	}
	p.PersistentKeepaliveV3 = pklv3.String

	p.Enabled = enabled != 0
	p.DownloadableConfig = p.PrivateKey != ""

	if p.PeerType == "" {
		p.PeerType = "client"
	}
	if p.PersistentKeepalive == 0 {
		p.PersistentKeepalive = 25
	}
	if p.ClientAllowedIPs == "" {
		p.ClientAllowedIPs = "0.0.0.0/0, ::/0"
	}

	return &p, nil
}

// checkValues guards everything that goes into a config file or a command.
// It runs on every write, so that no import path can skip it.
func (p *Peer) checkValues() error {
	q := *p
	if err := validate.SingleLineStrings(&q); err != nil {
		return err
	}
	if p.PublicKey != "" && strings.Trim(p.PublicKey+p.PresharedKey+p.PrivateKey, base64Chars) != "" {
		return fmt.Errorf("invalid characters in a key")
	}
	if err := validate.AllowedIPs(p.AllowedIPs); err != nil {
		return err
	}
	if err := validate.PeerEndpoint(p.Endpoint); err != nil {
		return err
	}
	return validate.Keepalive(p.PersistentKeepaliveV3)
}

const base64Chars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/=_-"

func insertPeer(p Peer) error {
	if err := p.checkValues(); err != nil {
		return err
	}
	_, err := db.DB().Exec(`
		INSERT INTO peers
		    (id, interface_id, name, public_key, private_key, preshared_key,
		     endpoint, allowed_ips, address, client_allowed_ips,
		     peer_type, group_id, persistent_keepalive, persistent_keepalive_v3, enabled,
		     created_at, updated_at, expired_at, one_time_link,
		     rate_down, rate_up, previous_group_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		p.ID, p.InterfaceID, p.Name, p.PublicKey, p.PrivateKey, p.PresharedKey,
		p.Endpoint, p.AllowedIPs, p.Address, p.ClientAllowedIPs,
		p.PeerType, p.GroupID, p.PersistentKeepalive, nullIfEmpty(p.PersistentKeepaliveV3), boolInt(p.Enabled),
		p.CreatedAt, p.UpdatedAt, p.ExpiredAt, p.OneTimeLink,
		p.RateDown, p.RateUp, p.PreviousGroupId,
	)
	return err
}

func updatePeer(p Peer) error {
	if err := p.checkValues(); err != nil {
		return err
	}
	_, err := db.DB().Exec(`
		UPDATE peers
		SET name = ?, endpoint = ?, allowed_ips = ?, address = ?,
		    client_allowed_ips = ?, group_id = ?, persistent_keepalive = ?,
		    persistent_keepalive_v3 = ?,
		    enabled = ?, updated_at = ?, expired_at = ?, one_time_link = ?,
		    rate_down = ?, rate_up = ?, previous_group_id = ?
		WHERE id = ?
	`,
		p.Name, p.Endpoint, p.AllowedIPs, p.Address,
		p.ClientAllowedIPs, p.GroupID, p.PersistentKeepalive,
		nullIfEmpty(p.PersistentKeepaliveV3),
		boolInt(p.Enabled), p.UpdatedAt, p.ExpiredAt, p.OneTimeLink,
		p.RateDown, p.RateUp, p.PreviousGroupId,
		p.ID,
	)
	return err
}

// ── Validation + helpers ──────────────────────────────────────────────────────

func validatePeerInput(inp PeerInput) error {
	if strings.TrimSpace(inp.Name) == "" {
		return fmt.Errorf("peer name is required")
	}
	if strings.TrimSpace(inp.PublicKey) == "" {
		return fmt.Errorf("public key is required")
	}
	if len(strings.TrimSpace(inp.PublicKey)) != 44 {
		return fmt.Errorf("public key must be 44 characters (base64)")
	}
	if strings.TrimSpace(inp.AllowedIPs) == "" {
		return fmt.Errorf("allowedIPs is required")
	}
	if inp.Endpoint != "" && !isValidEndpoint(inp.Endpoint) {
		return fmt.Errorf("endpoint must be in host:port format")
	}
	return nil
}

// isValidEndpoint checks "host:port" format.
func isValidEndpoint(ep string) bool {
	idx := strings.LastIndex(ep, ":")
	if idx < 1 {
		return false
	}
	port := ep[idx+1:]
	for _, c := range port {
		if c < '0' || c > '9' {
			return false
		}
	}
	return len(port) > 0
}

// nullIfEmpty converts "" to SQL NULL so persistent_keepalive_v3 stays
// unset (rather than an empty-string row value) for peers that don't use it.
func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func strOr(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func intOr(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

// normaliseExpiredAt accepts RFC3339, YYYY-MM-DD, or empty string.
// Returns normalised RFC3339 UTC string, or "" if input is empty/invalid.
func normaliseExpiredAt(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	// Try RFC3339 first
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	// Try YYYY-MM-DD (treat as end of day UTC)
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return ""
}
