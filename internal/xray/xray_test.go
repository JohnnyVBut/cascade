package xray

import (
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/JohnnyVBut/cascade/internal/db"
)

func initDB(t *testing.T) {
	t.Helper()
	if err := db.Init(t.TempDir()); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { db.Close() })
}

func enabled() Settings {
	s := defaults()
	s.Enabled, s.ServerName, s.XHTTPEnabled = true, "vpn.example.com", true
	return s
}

func TestSettings_DefaultsWhenNothingSaved(t *testing.T) {
	initDB(t)
	s, err := GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	if s != defaults() {
		t.Errorf("settings = %+v, want defaults", s)
	}
}

func TestSettings_SaveGeneratesSecretsAndKeepsThem(t *testing.T) {
	initDB(t)
	first, err := SaveSettings(enabled())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(first.PrivateKey)
	if err != nil {
		t.Fatalf("private key encoding: %v", err)
	}
	key, err := ecdh.X25519().NewPrivateKey(raw)
	if err != nil {
		t.Fatalf("private key: %v", err)
	}
	if got := base64.RawURLEncoding.EncodeToString(key.PublicKey().Bytes()); got != first.PublicKey {
		t.Errorf("public key does not match private key")
	}

	stored, err := GetSettings()
	if err != nil {
		t.Fatal(err)
	}
	if stored != first {
		t.Errorf("stored = %+v, want %+v", stored, first)
	}
	second, err := SaveSettings(stored)
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Errorf("saving again changed secrets, issued links would break")
	}

	js, _ := json.Marshal(first)
	if strings.Contains(string(js), first.PrivateKey) {
		t.Errorf("private key leaked into JSON")
	}
}

func TestSettings_Validate(t *testing.T) {
	cases := map[string]func(*Settings){
		"no server name":  func(s *Settings) { s.ServerName = "" },
		"ip as name":      func(s *Settings) { s.ServerName = "192.0.2.1" },
		"no transport":    func(s *Settings) { s.RealityEnabled, s.XHTTPEnabled = false, false },
		"bad port":        func(s *Settings) { s.RealityPort = 70000 },
		"dest no port":    func(s *Settings) { s.RealityDest = "127.0.0.1" },
		"same ports":      func(s *Settings) { s.XHTTPPort = s.RealityPort },
		"path with slash": func(s *Settings) { s.XHTTPPath = "abc/defghij" },
	}
	for name, breakIt := range cases {
		s := enabled()
		if err := s.fillSecrets(); err != nil {
			t.Fatal(err)
		}
		if err := s.Validate(); err != nil {
			t.Fatalf("base settings invalid: %v", err)
		}
		breakIt(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if err := defaults().Validate(); err != nil {
		t.Errorf("disabled entry must be savable: %v", err)
	}
}

func TestClients_CreateListDelete(t *testing.T) {
	initDB(t)
	if _, err := CreateClient("  "); err == nil {
		t.Error("empty name accepted")
	}
	c, err := CreateClient("phone")
	if err != nil {
		t.Fatal(err)
	}
	list, err := ListClients()
	if err != nil || len(list) != 1 || list[0] != *c {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := DeleteClient(c.ID); err != nil {
		t.Fatal(err)
	}
	if err := DeleteClient(c.ID); err == nil {
		t.Error("deleting twice must fail")
	}
}

type parsed struct {
	Inbounds []struct {
		Tag, Listen string
		Settings    struct {
			Clients []struct{ ID, Email, Flow string }
		}
	}
	Outbounds []struct{ Tag, Protocol string }
	Routing   struct {
		DomainStrategy string
		Rules          []struct {
			IP, User    []string
			OutboundTag string
		}
	}
}

func build(t *testing.T, s Settings, clients []Client) parsed {
	t.Helper()
	raw, err := BuildConfig(s, clients)
	if err != nil {
		t.Fatal(err)
	}
	var p parsed
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildConfig(t *testing.T) {
	s := enabled()
	if err := s.fillSecrets(); err != nil {
		t.Fatal(err)
	}
	p := build(t, s, []Client{
		{ID: "on", UUID: "u1", Enabled: true},
		{ID: "off", UUID: "u2", Enabled: false},
	})

	if len(p.Inbounds) != 2 {
		t.Fatalf("inbounds = %d, want 2", len(p.Inbounds))
	}
	for _, in := range p.Inbounds {
		if len(in.Settings.Clients) != 1 || in.Settings.Clients[0].Email != "on" {
			t.Errorf("%s: clients = %+v, want only the enabled one", in.Tag, in.Settings.Clients)
		}
	}
	if p.Inbounds[0].Settings.Clients[0].Flow != "xtls-rprx-vision" || p.Inbounds[1].Settings.Clients[0].Flow != "" {
		t.Errorf("flow belongs to Reality only")
	}
	if p.Inbounds[1].Listen != "127.0.0.1" {
		t.Errorf("XHTTP must listen on loopback only, got %s", p.Inbounds[1].Listen)
	}
	if p.Outbounds[0].Protocol != "blackhole" {
		t.Errorf("default outbound must drop traffic, got %s", p.Outbounds[0].Protocol)
	}
	first := p.Routing.Rules[0]
	if first.OutboundTag != "block" || len(first.IP) == 0 || p.Routing.DomainStrategy != "IPOnDemand" {
		t.Errorf("private ranges must be blocked before any user rule")
	}
}

func TestBuildConfig_NoClientsNoUserRule(t *testing.T) {
	s := enabled()
	if err := s.fillSecrets(); err != nil {
		t.Fatal(err)
	}
	// A rule with an empty user list would match everyone.
	if p := build(t, s, nil); len(p.Routing.Rules) != 1 {
		t.Errorf("rules = %+v, want only the private-range block", p.Routing.Rules)
	}
}

func TestShareLinks(t *testing.T) {
	s := enabled()
	if err := s.fillSecrets(); err != nil {
		t.Fatal(err)
	}
	l := ShareLinks(s, Client{UUID: "u1", Name: "my phone"})

	r, err := url.Parse(l.Reality)
	if err != nil {
		t.Fatal(err)
	}
	if r.Host != "vpn.example.com:8443" || r.User.Username() != "u1" ||
		r.Query().Get("pbk") != s.PublicKey || r.Query().Get("sid") != s.ShortID {
		t.Errorf("reality link = %s", l.Reality)
	}
	if strings.Contains(l.Reality+l.XHTTP, s.PrivateKey) {
		t.Errorf("private key in a share link")
	}
	x, err := url.Parse(l.XHTTP)
	if err != nil {
		t.Fatal(err)
	}
	if x.Host != "vpn.example.com:443" || x.Query().Get("path") != "/"+s.XHTTPPath {
		t.Errorf("xhttp link = %s", l.XHTTP)
	}

	s.XHTTPEnabled = false
	if l := ShareLinks(s, Client{UUID: "u1"}); l.XHTTP != "" {
		t.Errorf("link for a disabled transport")
	}
}

func TestBuildConfig_ClientExits(t *testing.T) {
	s := enabled()
	if err := s.fillSecrets(); err != nil {
		t.Fatal(err)
	}
	raw, err := BuildConfig(s, []Client{
		{ID: "plain", UUID: "u1", Enabled: true},
		{ID: "routed", UUID: "u2", Enabled: true, Exit: ExitRules, Mark: 0x10002},
	})
	if err != nil {
		t.Fatal(err)
	}
	var p struct {
		Outbounds []struct {
			Tag            string
			StreamSettings struct{ Sockopt struct{ Mark int } }
		}
		Routing struct {
			Rules []struct {
				User        []string
				OutboundTag string
			}
		}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if len(p.Outbounds) != 3 || p.Outbounds[2].Tag != "exit-routed" || p.Outbounds[2].StreamSettings.Sockopt.Mark != 0x10002 {
		t.Errorf("outbounds = %+v", p.Outbounds)
	}
	for _, r := range p.Routing.Rules {
		if r.OutboundTag == "direct" && (len(r.User) != 1 || r.User[0] != "plain") {
			t.Errorf("a routed client must not leave directly: %v", r.User)
		}
	}
}

func TestSetClientExit(t *testing.T) {
	initDB(t)
	c, err := CreateClient("phone")
	if err != nil {
		t.Fatal(err)
	}
	if c.Exit != ExitDirect || c.Mark != 0 {
		t.Errorf("new client = %+v", c)
	}
	if err := SetClientExit(c.ID, ExitGateway, "nope"); err == nil {
		t.Error("unknown gateway accepted")
	}
	if err := SetClientExit(c.ID, "elsewhere", ""); err == nil {
		t.Error("unknown exit accepted")
	}
	if err := SetClientExit(c.ID, ExitRules, "ignored"); err != nil {
		t.Fatal(err)
	}
	list, err := ListClients()
	if err != nil || list[0].Exit != ExitRules || list[0].ExitID != "" || list[0].Mark <= 0x10000 || list[0].Mark >= 0x20000 {
		t.Errorf("list = %+v, %v", list, err)
	}
}

func TestBuildConfig_DNSThroughGateway(t *testing.T) {
	s := enabled()
	if err := s.fillSecrets(); err != nil {
		t.Fatal(err)
	}
	clients := []Client{{ID: "c", UUID: "u", Enabled: true}, {ID: "r", UUID: "v", Enabled: true, Exit: ExitRules, Mark: 0x10001}}
	raw, err := BuildConfig(s, clients)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "dns-query") {
		t.Error("the server's resolver is the default")
	}

	s.DNSExit, s.DNSExitID = ExitGateway, "g1"
	if raw, err = BuildConfig(s, clients); err != nil {
		t.Fatal(err)
	}
	var p struct {
		DNS       struct{ Tag string }
		Outbounds []struct {
			Tag            string
			Settings       struct{ DomainStrategy string }
			StreamSettings struct{ Sockopt struct{ Mark int } }
		}
		Routing struct {
			Rules []struct {
				InboundTag  []string
				OutboundTag string
			}
		}
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	if p.DNS.Tag != "dns-query" || p.Routing.Rules[0].OutboundTag != "dns-exit" || p.Routing.Rules[0].InboundTag[0] != "dns-query" {
		t.Errorf("DNS queries must be routed first: %+v", p.Routing.Rules)
	}
	for _, o := range p.Outbounds {
		if o.Tag == "dns-exit" && o.StreamSettings.Sockopt.Mark != 0x20000 {
			t.Errorf("mark = %d", o.StreamSettings.Sockopt.Mark)
		}
		if (o.Tag == "direct" || strings.HasPrefix(o.Tag, "exit-")) && o.Settings.DomainStrategy != "ForceIPv4" {
			t.Error("direct clients must not use the server's resolver either")
		}
	}
}

func TestSettings_DNSExit(t *testing.T) {
	initDB(t)
	s := enabled()
	s.DNSExit, s.DNSExitID = ExitGateway, "missing"
	if _, err := SaveSettings(s); err == nil {
		t.Error("unknown gateway accepted")
	}
	s.DNSExit = "nowhere"
	if _, err := SaveSettings(s); err == nil {
		t.Error("unknown kind accepted")
	}
	s.DNSExit, s.DNSExitID = "", ""
	saved, err := SaveSettings(s)
	if err != nil || saved.DNSExit != DNSServer {
		t.Fatalf("%+v, %v", saved, err)
	}
	if _, _, _, ok := saved.DNSRoute(); ok {
		t.Error("no route for the server's resolver")
	}
}

// A client must reach neither this server nor its networks, by any address, and
// every direct way out must check the address it really connects to.
func TestBlockedRanges_ServerItself(t *testing.T) {
	orig := hostAddresses
	t.Cleanup(func() { hostAddresses = orig })
	hostAddresses = func() ([]net.Addr, error) {
		return []net.Addr{
			&net.IPNet{IP: net.ParseIP("203.0.113.7"), Mask: net.CIDRMask(24, 32)},
			&net.IPNet{IP: net.ParseIP("2001:db8::7"), Mask: net.CIDRMask(64, 128)},
			&net.IPNet{IP: net.ParseIP("10.8.0.1"), Mask: net.CIDRMask(24, 32)},
		}, nil
	}
	got := blockedRanges()
	for _, want := range []string{"203.0.113.7/32", "2001:db8::7/128", "::/128", "127.0.0.0/8"} {
		if !slices.Contains(got, want) {
			t.Errorf("blockedRanges() lacks %s: %v", want, got)
		}
	}
	if slices.Contains(got, "10.8.0.1/32") {
		t.Error("private addresses are covered by the ranges, not listed again")
	}
}
