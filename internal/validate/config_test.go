package validate

import "testing"

func TestInjectionIsRejected(t *testing.T) {
	bad := map[string]error{
		"ports":     Ports("80; id"),
		"address":   Address("1.1.1.1; id"),
		"option":    Address("-j"),
		"allowed":   AllowedIPs("10.0.0.2/32; id"),
		"endpoint":  PeerEndpoint("a:1; id"),
		"subst":     PeerEndpoint("$(id):1"),
		"newline":   PeerEndpoint("a\nPostUp = id:1"),
		"keepalive": Keepalive("1; id"),
		"line":      SingleLine("name", "x\n[Interface]\nPostUp = id"),
	}
	for name, err := range bad {
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestNormalValuesPass(t *testing.T) {
	for _, err := range []error{
		Ports(""), Ports("443"), Ports("80, 443"), Ports("8000-8100,53"),
		Address("10.0.0.1"), Address("10.0.0.0/8"), Address("vpn.example.com"),
		AllowedIPs("10.0.0.2/32, fd00::/64"), PeerEndpoint("host.example.com:51820"),
		PeerEndpoint("[2001:db8::1]:51820"), Keepalive("25"), Keepalive("10-30"), Keepalive("off"),
		SingleLine("name", "Ноутбук Жени — 2"),
	} {
		if err != nil {
			t.Error(err)
		}
	}
	if got := OneLine("a\r\nb"); got != "ab" {
		t.Errorf("OneLine = %q", got)
	}
}
