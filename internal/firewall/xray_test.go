package firewall

import (
	"reflect"
	"testing"
)

func mark(n int) *int { return &n }

func TestIsXrayInterface(t *testing.T) {
	for s, want := range map[string]bool{
		"xray": true, "xray:0f9a-12": true,
		"xray:": false, "xray:x; rm": false, "vless1": false, "wg10": false, "any": false,
	} {
		if isXrayInterface(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestMirrorCommands(t *testing.T) {
	m := &Manager{}
	byClient := map[string]int{"xray:aaaa": 65537}
	pbr := func(iface string) Rule {
		return Rule{
			ID: "11111111-2222", Enabled: true, Interface: iface, Protocol: "any", Action: "accept",
			Source: Endpoint{Type: "any"}, Destination: Endpoint{Type: "cidr", Value: "198.51.100.0/24", Invert: true},
			GatewayID: "gw", Fwmark: mark(1000),
		}
	}
	got := func(r Rule) []string {
		out, err := m.mirrorCommands(&r, byClient)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}

	want := []string{
		"iptables-nft -t mangle -A FIREWALL_XRAY ! -d 198.51.100.0/24 -j MARK --set-mark 1000",
		"iptables-nft -t mangle -A FIREWALL_XRAY -m mark ! --mark 0x10000/0xffff0000 -j RETURN",
		"iptables-nft -t nat -A FIREWALL_XRAY_NAT -m mark --mark 1000 -m addrtype --src-type LOCAL -j MASQUERADE",
	}
	for _, iface := range []string{"", "any", "xray"} {
		if c := got(pbr(iface)); !reflect.DeepEqual(c, want) {
			t.Errorf("interface %q:\n%q", iface, c)
		}
	}
	one := got(pbr("xray:aaaa"))
	if len(one) != 3 || one[0] != "iptables-nft -t mangle -A FIREWALL_XRAY ! -d 198.51.100.0/24 -m mark --mark 65537 -j MARK --set-mark 1000" {
		t.Errorf("one client: %q", one)
	}

	// Rules that cannot concern a VLESS client.
	bySource := pbr("any")
	bySource.Source = Endpoint{Type: "cidr", Value: "10.0.0.2/32"}
	disabled := pbr("any")
	disabled.Enabled = false
	for name, r := range map[string]Rule{"wg rule": pbr("wg10"), "source": bySource, "disabled": disabled, "another client": pbr("xray:bbbb")} {
		if c := got(r); c != nil {
			t.Errorf("%s: %q", name, c)
		}
	}

	accept := pbr("any")
	accept.GatewayID, accept.Fwmark = "", nil
	if c := got(accept); len(c) != 1 || c[0] != "iptables-nft -t mangle -A FIREWALL_XRAY ! -d 198.51.100.0/24 -j RETURN" {
		t.Errorf("accept without gateway: %q", c)
	}
}

func TestClientExitRules(t *testing.T) {
	m := &Manager{}
	m.SetXrayClients(func() []XrayClient {
		return []XrayClient{
			{ID: "direct"},
			{ID: "rules", Mark: 0x10002, Rules: true},
			{ID: "gw", Name: "phone", Mark: 0x20003, Gateway: "g1"},
			{ID: "grp", Mark: 0x20004, Group: "p1"},
		}
	})
	rules := m.clientExitRules()
	if len(rules) != 2 || rules[0].GatewayID != "g1" || *rules[0].Fwmark != 0x20003 || rules[1].GatewayGroupID != "p1" {
		t.Fatalf("rules = %+v", rules)
	}
	if !isClientExit(&rules[0]) || rules[0].FallbackToDefault {
		t.Error("client exits never fall back to the default route")
	}
}

func TestMarksInRange(t *testing.T) {
	out := "950:\tfrom all fwmark 0x20003 lookup 131075\n500:\tfrom all fwmark 0x4e20 lookup 20000\n1000:\tfrom all fwmark 0x3e8 lookup 1000\n"
	if got := marksInRange(out, 0x20000, 0x30000); !reflect.DeepEqual(got, []int{0x20003}) {
		t.Errorf("got %v", got)
	}
}
