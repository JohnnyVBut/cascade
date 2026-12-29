package nat

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/JohnnyVBut/cascade/internal/aliases"
	"github.com/JohnnyVBut/cascade/internal/db"
)

func initTestDB(t *testing.T) *Manager {
	t.Helper()
	dir, err := os.MkdirTemp("", "cascade-nat-test-*")
	if err != nil {
		t.Fatalf("TempDir: %v", err)
	}
	if err := db.Init(dir); err != nil {
		t.Fatalf("db.Init: %v", err)
	}
	t.Cleanup(func() {
		db.Close()
		os.RemoveAll(dir)
	})
	return New(nil) // nil aliases.Manager — alias-based source resolution is skipped
}

// ── isIPOrCIDR ────────────────────────────────────────────────────────────────

func TestIsIPOrCIDR_Valid(t *testing.T) {
	cases := []string{
		"10.0.0.0/24",
		"192.168.1.0/16",
		"1.2.3.4",
		"0.0.0.0/0",
	}
	for _, s := range cases {
		t.Run(s, func(t *testing.T) {
			if !isIPOrCIDR(s) {
				t.Errorf("isIPOrCIDR(%q) = false, want true", s)
			}
		})
	}
}

func TestIsIPOrCIDR_Invalid(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"letters", "abc"},
		{"shell injection", "10.0.0.0; id"},
		{"ipv6", "::1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isIPOrCIDR(tc.input) {
				t.Errorf("isIPOrCIDR(%q) = true, want false", tc.input)
			}
		})
	}
}

// ── isIPv4Addr ────────────────────────────────────────────────────────────────

func TestIsIPv4Addr_Valid(t *testing.T) {
	cases := []string{"1.2.3.4", "10.0.0.1", "255.255.255.255"}
	for _, s := range cases {
		t.Run(s, func(t *testing.T) {
			if !isIPv4Addr(s) {
				t.Errorf("isIPv4Addr(%q) = false, want true", s)
			}
		})
	}
}

func TestIsIPv4Addr_Invalid(t *testing.T) {
	cases := []struct {
		name  string
		input string
	}{
		{"empty", ""},
		{"cidr", "10.0.0.0/24"},
		{"letters", "abc"},
		{"shell injection", "1.2.3.4; rm"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if isIPv4Addr(tc.input) {
				t.Errorf("isIPv4Addr(%q) = true, want false", tc.input)
			}
		})
	}
}

// ── validate ──────────────────────────────────────────────────────────────────

func TestValidate_Valid_MASQUERADE(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{
		Name:         "My Rule",
		OutInterface: "eth0",
		Type:         "MASQUERADE",
	}
	if err := m.validate(inp); err != nil {
		t.Errorf("validate valid MASQUERADE: %v", err)
	}
}

func TestValidate_Valid_SNAT(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{
		Name:         "SNAT Rule",
		OutInterface: "eth0",
		Type:         "SNAT",
		ToSource:     "1.2.3.4",
	}
	if err := m.validate(inp); err != nil {
		t.Errorf("validate valid SNAT: %v", err)
	}
}

func TestValidate_EmptyName_Error(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{OutInterface: "eth0", Type: "MASQUERADE"}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for empty name, got nil")
	}
}

func TestValidate_EmptyInterface_Error(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{Name: "test", Type: "MASQUERADE"}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for empty outInterface, got nil")
	}
}

func TestValidate_InvalidInterfaceName_Error(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{Name: "test", OutInterface: "eth0; rm -rf /", Type: "MASQUERADE"}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for shell injection in interface, got nil")
	}
}

func TestValidate_InvalidType_Error(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{Name: "test", OutInterface: "eth0", Type: "DNAT"}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for invalid type 'DNAT', got nil")
	}
}

func TestValidate_SNATRequiresToSource(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{Name: "test", OutInterface: "eth0", Type: "SNAT", ToSource: ""}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for SNAT without toSource, got nil")
	}
}

func TestValidate_SNATBadToSourceIP(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{Name: "test", OutInterface: "eth0", Type: "SNAT", ToSource: "not-an-ip"}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for SNAT with non-IP toSource, got nil")
	}
}

func TestValidate_InvalidSourceCIDR(t *testing.T) {
	m := &Manager{}
	inp := NatRuleInput{
		Name: "test", OutInterface: "eth0", Type: "MASQUERADE",
		Source: "bad-cidr",
	}
	if err := m.validate(inp); err == nil {
		t.Error("expected error for invalid source CIDR, got nil")
	}
}

// ── NatRule JSON marshaling ───────────────────────────────────────────────────

func TestNatRule_JSONRoundTrip(t *testing.T) {
	rule := NatRule{
		ID:           "abc-123",
		Name:         "Test Rule",
		Source:       "10.8.0.0/24",
		OutInterface: "eth0",
		Type:         "MASQUERADE",
		Enabled:      true,
		OrderIdx:     1,
		CreatedAt:    "2026-01-01T00:00:00Z",
	}

	data, err := json.Marshal(rule)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}

	var got NatRule
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	if got.ID != rule.ID {
		t.Errorf("ID = %q, want %q", got.ID, rule.ID)
	}
	if got.Type != "MASQUERADE" {
		t.Errorf("Type = %q, want 'MASQUERADE'", got.Type)
	}
	if !got.Enabled {
		t.Error("Enabled should be true")
	}
}

// ── buildCmds (pure, no kernel calls) ────────────────────────────────────────

func TestBuildCmds_MASQUERADE_NoSource(t *testing.T) {
	m := &Manager{am: nil}
	rule := &NatRule{
		OutInterface: "eth0",
		Type:         "MASQUERADE",
		Source:       "",
	}
	cmds, err := m.buildCmds(rule, "A")
	if err != nil {
		t.Fatalf("buildCmds: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	cmd := cmds[0]
	expected := "iptables-nft -t nat -A POSTROUTING -o eth0 -j MASQUERADE"
	if cmd != expected {
		t.Errorf("buildCmds = %q, want %q", cmd, expected)
	}
}

func TestBuildCmds_MASQUERADE_WithSource(t *testing.T) {
	m := &Manager{am: nil}
	rule := &NatRule{
		OutInterface: "eth0",
		Type:         "MASQUERADE",
		Source:       "10.8.0.0/24",
	}
	cmds, err := m.buildCmds(rule, "A")
	if err != nil {
		t.Fatalf("buildCmds: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	expected := "iptables-nft -t nat -A POSTROUTING -s 10.8.0.0/24 -o eth0 -j MASQUERADE"
	if cmds[0] != expected {
		t.Errorf("buildCmds = %q, want %q", cmds[0], expected)
	}
}

func TestBuildCmds_SNAT(t *testing.T) {
	m := &Manager{am: nil}
	rule := &NatRule{
		OutInterface: "eth0",
		Type:         "SNAT",
		ToSource:     "1.2.3.4",
		Source:       "10.0.0.0/8",
	}
	cmds, err := m.buildCmds(rule, "A")
	if err != nil {
		t.Fatalf("buildCmds: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	expected := "iptables-nft -t nat -A POSTROUTING -s 10.0.0.0/8 -o eth0 -j SNAT --to-source 1.2.3.4"
	if cmds[0] != expected {
		t.Errorf("buildCmds = %q, want %q", cmds[0], expected)
	}
}

func TestBuildCmds_DeleteAction(t *testing.T) {
	m := &Manager{am: nil}
	rule := &NatRule{
		OutInterface: "wg10",
		Type:         "MASQUERADE",
	}
	cmds, err := m.buildCmds(rule, "D")
	if err != nil {
		t.Fatalf("buildCmds D: %v", err)
	}
	if len(cmds) != 1 {
		t.Fatalf("expected 1 cmd, got %d", len(cmds))
	}
	expected := "iptables-nft -t nat -D POSTROUTING -o wg10 -j MASQUERADE"
	if cmds[0] != expected {
		t.Errorf("buildCmds D = %q, want %q", cmds[0], expected)
	}
}

// ── GetAutoNatRules ───────────────────────────────────────────────────────────

func TestGetAutoNatRules_EmptyList(t *testing.T) {
	m := &Manager{}
	rules := m.GetAutoNatRules(nil)
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules for nil input, got %d", len(rules))
	}
	rules = m.GetAutoNatRules([]IfaceInfo{})
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules for empty input, got %d", len(rules))
	}
}

func TestGetAutoNatRules_EnabledWithAddress(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "10.8.0.1/24", Enabled: true},
	}
	rules := m.GetAutoNatRules(ifaces)
	if len(rules) != 1 {
		t.Fatalf("expected 1 auto rule, got %d", len(rules))
	}
	r := rules[0]
	if !r.Auto {
		t.Error("expected Auto=true")
	}
	if r.InterfaceID != "wg10" {
		t.Errorf("InterfaceID = %q, want %q", r.InterfaceID, "wg10")
	}
	if r.Type != "MASQUERADE" {
		t.Errorf("Type = %q, want MASQUERADE", r.Type)
	}
	if !r.Enabled {
		t.Error("expected Enabled=true for auto rule")
	}
	// Source should be the network address, not the host address.
	if r.Source != "10.8.0.0/24" {
		t.Errorf("Source = %q, want 10.8.0.0/24", r.Source)
	}
	if r.OutInterface != "$ISP" {
		t.Errorf("OutInterface = %q, want $ISP", r.OutInterface)
	}
}

func TestGetAutoNatRules_NatDisabledTrue(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "10.8.0.1/24", Enabled: true, NatDisabled: true},
	}
	rules := m.GetAutoNatRules(ifaces)
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules when NatDisabled=true, got %d", len(rules))
	}
}

func TestGetAutoNatRules_DisableRoutesTrue(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "10.8.0.1/24", Enabled: true, DisableRoutes: true},
	}
	rules := m.GetAutoNatRules(ifaces)
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules when DisableRoutes=true, got %d", len(rules))
	}
}

func TestGetAutoNatRules_NotEnabled(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "10.8.0.1/24", Enabled: false},
	}
	rules := m.GetAutoNatRules(ifaces)
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules for disabled interface, got %d", len(rules))
	}
}

func TestGetAutoNatRules_NoAddress(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "", Enabled: true},
	}
	rules := m.GetAutoNatRules(ifaces)
	if len(rules) != 0 {
		t.Errorf("expected 0 auto rules for interface with empty address, got %d", len(rules))
	}
}

func TestGetAutoNatRules_MultipleInterfaces(t *testing.T) {
	m := &Manager{}
	ifaces := []IfaceInfo{
		{ID: "wg10", Name: "Hub", Address: "10.8.0.1/24", Enabled: true},
		{ID: "wg11", Name: "S2S", Address: "10.9.0.1/24", Enabled: true, DisableRoutes: true},
		{ID: "wg12", Name: "Opt", Address: "10.10.0.1/24", Enabled: true, NatDisabled: true},
		{ID: "wg13", Name: "Stopped", Address: "10.11.0.1/24", Enabled: false},
		{ID: "wg14", Name: "Client2", Address: "10.12.0.1/24", Enabled: true},
	}
	rules := m.GetAutoNatRules(ifaces)
	// Only wg10 and wg14 should produce auto rules.
	if len(rules) != 2 {
		t.Fatalf("expected 2 auto rules, got %d: %+v", len(rules), rules)
	}
	ids := map[string]bool{}
	for _, r := range rules {
		ids[r.InterfaceID] = true
	}
	if !ids["wg10"] {
		t.Error("expected auto rule for wg10")
	}
	if !ids["wg14"] {
		t.Error("expected auto rule for wg14")
	}
}

func TestGetAutoNatRules_AutoFieldJSON(t *testing.T) {
	// Auto=false should be omitted from JSON (omitempty).
	noAutoJSON, _ := json.Marshal(NatRule{
		ID:   "abc",
		Name: "test",
		Auto: false,
	})
	s := string(noAutoJSON)
	if strings.Contains(s, `"auto"`) {
		t.Errorf("expected Auto field to be omitted when false, got: %s", s)
	}

	// Auto=true and InterfaceID should appear.
	withAutoJSON, _ := json.Marshal(NatRule{
		ID:          "xyz",
		Name:        "auto rule",
		Auto:        true,
		InterfaceID: "wg10",
	})
	s2 := string(withAutoJSON)
	if !strings.Contains(s2, `"auto":true`) {
		t.Errorf("expected Auto=true to be present, got: %s", s2)
	}
	if !strings.Contains(s2, `"interfaceId":"wg10"`) {
		t.Errorf("expected interfaceId to be present, got: %s", s2)
	}
}

// ── CRUD with DB ─────────────────────────────────────────────────────────────

func TestGetRules_EmptyOnFreshDB(t *testing.T) {
	m := initTestDB(t)
	rules, err := m.GetRules()
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}
	if len(rules) != 0 {
		t.Errorf("expected 0 rules on fresh DB, got %d", len(rules))
	}
}

func TestGetRule_NotFound(t *testing.T) {
	m := initTestDB(t)
	rule, err := m.GetRule("no-such-id")
	if err != nil {
		t.Fatalf("GetRule: %v", err)
	}
	if rule != nil {
		t.Errorf("expected nil for unknown ID, got %+v", rule)
	}
}

// ── removeRule / activeAddCommands: reference counting across rules ────────
// Regression: editing one NAT rule's source away from a shared client-subnet
// deleted the MASQUERADE lines a second, untouched NAT rule still needed —
// iptables only stores an identical line once, so removeRule must not delete
// a line another enabled rule still resolves to.

// insertNatRuleDirect writes a rule straight into nat_rules, bypassing
// AddRule (which would call applyRule and hit a real "iptables-nft" binary
// unavailable in this test environment).
func insertNatRuleDirect(t *testing.T, m *Manager, r NatRule) {
	t.Helper()
	_, err := db.DB().Exec(`
		INSERT INTO nat_rules
		    (id, name, source, source_alias_id, out_interface, type,
		     to_source, comment, enabled, order_idx, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`,
		r.ID, r.Name, r.Source, r.SourceAliasID, r.OutInterface,
		r.Type, r.ToSource, r.Comment, boolInt(r.Enabled), r.OrderIdx, r.CreatedAt,
	)
	if err != nil {
		t.Fatalf("insertNatRuleDirect: %v", err)
	}
}

func TestActiveAddCommands_OverlappingSourceStillCountsOtherRule(t *testing.T) {
	m := initTestDB(t)
	insertNatRuleDirect(t, m, NatRule{
		ID: "nat2", Name: "NAT2", Source: "10.10.230.0/24", OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: true,
	})
	insertNatRuleDirect(t, m, NatRule{
		ID: "nat3", Name: "NAT3", Source: "10.10.5.2", OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: true,
	})

	// Excluding NAT3 itself: only NAT2's command should show up as "in use".
	inUse, err := m.activeAddCommands(map[string]bool{"nat3": true})
	if err != nil {
		t.Fatalf("activeAddCommands: %v", err)
	}
	want := "iptables-nft -t nat -A POSTROUTING -s 10.10.230.0/24 -o enp0s3 -j MASQUERADE"
	if !inUse[want] {
		t.Errorf("activeAddCommands(exclude nat3) = %v, want to contain %q", inUse, want)
	}
	if len(inUse) != 1 {
		t.Errorf("activeAddCommands(exclude nat3) = %v, want exactly 1 entry (NAT3 must not count itself)", inUse)
	}
}

// Two rules leaving together must not keep each other's shared line alive.
func TestRemovingBothSharingRulesDeletesTheLineOnce(t *testing.T) {
	m := initTestDB(t)
	for _, id := range []string{"a", "b"} {
		insertNatRuleDirect(t, m, NatRule{
			ID: id, Name: id, Source: "10.10.5.0/24", OutInterface: "enp0s3",
			Type: "MASQUERADE", Enabled: true,
		})
	}
	inUse, err := m.activeAddCommands(map[string]bool{"a": true, "b": true})
	if err != nil {
		t.Fatalf("activeAddCommands: %v", err)
	}
	del := "iptables-nft -t nat -D POSTROUTING -s 10.10.5.0/24 -o enp0s3 -j MASQUERADE"
	seen := map[string]bool{}
	if got := linesToDelete([]string{del}, inUse, seen); len(got) != 1 {
		t.Errorf("first rule: %v, want the line deleted", got)
	}
	if got := linesToDelete([]string{del}, inUse, seen); len(got) != 0 {
		t.Errorf("second rule: %v, want nothing (already deleted)", got)
	}
}

func TestActiveAddCommands_DisabledRuleDoesNotCount(t *testing.T) {
	m := initTestDB(t)
	insertNatRuleDirect(t, m, NatRule{
		ID: "nat2", Name: "NAT2", Source: "10.10.230.0/24", OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: false, // disabled
	})

	inUse, err := m.activeAddCommands(map[string]bool{"nat3": true})
	if err != nil {
		t.Fatalf("activeAddCommands: %v", err)
	}
	if len(inUse) != 0 {
		t.Errorf("activeAddCommands should ignore disabled rules, got %v", inUse)
	}
}

func TestActiveAddCommands_NoOverlapEmptySet(t *testing.T) {
	m := initTestDB(t)
	insertNatRuleDirect(t, m, NatRule{
		ID: "nat2", Name: "NAT2", Source: "10.10.5.2", OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: true,
	})

	inUse, err := m.activeAddCommands(map[string]bool{"nat3": true})
	if err != nil {
		t.Fatalf("activeAddCommands: %v", err)
	}
	want := "iptables-nft -t nat -A POSTROUTING -s 10.10.5.2 -o enp0s3 -j MASQUERADE"
	if !inUse[want] {
		t.Errorf("activeAddCommands should include NAT2's own distinct command, got %v", inUse)
	}
}

// ── RemoveForAlias / RestoreForAlias: nested group membership ──────────────
// Regression: a NAT rule's SourceAliasID points at a top-level group. Editing
// a MEMBER alias nested inside that group (not the group itself) must still
// resync the rule's kernel state — plain ID equality against the edited
// alias missed this, so the rule's kernel lines silently went stale.

func TestAliasTreeContains_DirectMatch(t *testing.T) {
	m := initTestDB(t)
	if !m.aliasTreeContains("a", "a", map[string]bool{}) {
		t.Error("an alias must be considered to contain itself")
	}
}

func TestAliasTreeContains_NestedMember(t *testing.T) {
	if err := db.Init(t.TempDir()); err != nil {
		t.Fatalf("db.Init: %v", err)
	}
	t.Cleanup(db.Close)

	am := aliases.New(nil)
	m := &Manager{am: am}

	network, err := am.Create(aliases.Alias{Name: "client_networks", Type: "network", Entries: []string{"10.10.200.0/24"}})
	if err != nil {
		t.Fatalf("create network alias: %v", err)
	}
	group, err := am.Create(aliases.Alias{Name: "ru_vpn_clients", Type: "group", MemberIDs: []string{network.ID}})
	if err != nil {
		t.Fatalf("create group alias: %v", err)
	}

	if !m.aliasTreeContains(group.ID, network.ID, map[string]bool{}) {
		t.Error("aliasTreeContains should find the nested network alias inside the group")
	}
	if m.aliasTreeContains(group.ID, "no-such-id", map[string]bool{}) {
		t.Error("aliasTreeContains should not match an unrelated alias id")
	}
}

func TestRestoreForAlias_ResyncsRuleWhenNestedMemberChanges(t *testing.T) {
	am := aliases.New(nil)
	m := &Manager{am: am}
	if err := db.Init(t.TempDir()); err != nil {
		t.Fatalf("db.Init: %v", err)
	}
	t.Cleanup(db.Close)

	network, err := am.Create(aliases.Alias{Name: "client_networks", Type: "network", Entries: []string{"10.10.200.0/24"}})
	if err != nil {
		t.Fatalf("create network alias: %v", err)
	}
	group, err := am.Create(aliases.Alias{Name: "ru_vpn_clients", Type: "group", MemberIDs: []string{network.ID}})
	if err != nil {
		t.Fatalf("create group alias: %v", err)
	}

	insertNatRuleDirect(t, m, NatRule{
		ID: "nat2", Name: "NAT2", SourceAliasID: group.ID, OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: true,
	})
	insertNatRuleDirect(t, m, NatRule{
		ID: "nat3", Name: "NAT3", Source: "10.10.5.2", OutInterface: "enp0s3",
		Type: "MASQUERADE", Enabled: true,
	})

	// RestoreForAlias/RemoveForAlias are called with the NESTED alias's ID
	// (the one actually edited), not the group's ID — this exercises
	// rulesReferencingAlias exactly as they do, and must still select NAT2
	// via the group it belongs to, while leaving the unrelated NAT3 out.
	matched, err := m.rulesReferencingAlias(network.ID)
	if err != nil {
		t.Fatalf("rulesReferencingAlias: %v", err)
	}
	if len(matched) != 1 || matched[0].ID != "nat2" {
		t.Errorf("rulesReferencingAlias(%s) = %v, want exactly [NAT2] (matched via its group %s)", network.ID, matched, group.ID)
	}
}
