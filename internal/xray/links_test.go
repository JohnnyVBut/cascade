package xray

import (
	"encoding/json"
	"strings"
	"testing"
)

func listener(t *testing.T, send, accept bool) Link {
	t.Helper()
	l, err := NewListener(Link{Name: "ru", Enabled: true, Port: 9443, ServerName: "vpn.example.com", Send: send, Accept: accept})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

type linkConf struct {
	Inbounds []struct {
		Tag, Protocol string
		Port          int
		Settings      struct {
			Name    string
			Clients []struct {
				ID, Email string
				Reverse   *struct{ Tag string }
			}
		}
	}
	Outbounds []struct {
		Tag, Protocol string
		Settings      struct {
			ID         string
			Reverse    *struct{ Tag string }
			FinalRules []struct {
				Action string
				IP     []string
			}
		}
	}
	Routing struct {
		Rules []struct {
			InboundTag, User []string
			OutboundTag      string
		}
	}
}

func linkConfig(t *testing.T, links ...Link) linkConf {
	t.Helper()
	raw, err := BuildLinkConfig(links)
	if err != nil {
		t.Fatal(err)
	}
	var c linkConf
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatal(err)
	}
	return c
}

// tags lists "inbounds | outbounds | rules" so each combination reads at a glance.
func tags(c linkConf) string {
	var in, out, rules []string
	for _, i := range c.Inbounds {
		in = append(in, i.Tag)
	}
	for _, o := range c.Outbounds {
		out = append(out, o.Tag)
	}
	for _, r := range c.Routing.Rules {
		from := strings.Join(append(r.InboundTag, r.User...), "+")
		rules = append(rules, from+">"+r.OutboundTag)
	}
	return strings.Join(in, ",") + " | " + strings.Join(out, ",") + " | " + strings.Join(rules, ",")
}

func TestLinkConfig_AllCombinations(t *testing.T) {
	cases := []struct {
		send, accept     bool // on the listening server
		listener, dialer string
	}{
		{true, false, // the dialer is the exit
			"tun-vless1,in-vless1 | block | tun-vless1>r-vless1",
			" | block,exit-vless1,rev-vless1 | from-vless1>exit-vless1"},
		{false, true, // the listener is the exit
			"in-vless1 | block,exit-vless1 | fwd-vless1>exit-vless1",
			"tun-vless1 | block,out-vless1 | tun-vless1>out-vless1"},
		{true, true,
			"tun-vless1,in-vless1 | block,exit-vless1 | tun-vless1>r-vless1,fwd-vless1>exit-vless1",
			"tun-vless1 | block,exit-vless1,out-vless1,rev-vless1 | tun-vless1>out-vless1,from-vless1>exit-vless1"},
	}
	for _, c := range cases {
		l := listener(t, c.send, c.accept)
		l.Index = 1
		d := NewDialer("nl", l.PeerParams("192.0.2.1"))
		d.Index = 1
		if got := tags(linkConfig(t, l)); got != c.listener {
			t.Errorf("listener send=%v accept=%v:\n got %s\nwant %s", c.send, c.accept, got, c.listener)
		}
		if got := tags(linkConfig(t, d)); got != c.dialer {
			t.Errorf("dialer (listener send=%v accept=%v):\n got %s\nwant %s", c.send, c.accept, got, c.dialer)
		}
	}
}

func TestLinkConfig_CredentialsMatchBetweenHalves(t *testing.T) {
	l := listener(t, true, true)
	l.Index = 1
	d := NewDialer("nl", l.PeerParams("192.0.2.1"))
	d.Index = 3
	lc, dc := linkConfig(t, l), linkConfig(t, d)

	users := map[string]bool{} // id → is reverse
	for _, in := range lc.Inbounds {
		for _, u := range in.Settings.Clients {
			users[u.ID] = u.Reverse != nil
		}
	}
	for _, o := range dc.Outbounds {
		if o.Protocol != "vless" {
			continue
		}
		reverse, known := users[o.Settings.ID]
		if !known || reverse != (o.Settings.Reverse != nil) {
			t.Errorf("%s does not match a listener user", o.Tag)
		}
	}
}

func TestLinkConfig_ExitRules(t *testing.T) {
	l := listener(t, false, true)
	l.Index = 1
	l.AllowedNetworks = []string{"192.168.10.0/24"}
	c := linkConfig(t, l)
	rules := c.Outbounds[1].Settings.FinalRules
	if len(rules) != 3 || rules[0].Action != "allow" || rules[0].IP[0] != "192.168.10.0/24" ||
		rules[1].Action != "block" || rules[2].Action != "allow" {
		t.Errorf("rules = %+v", rules)
	}
	l.AllowedNetworks = nil
	if rules = linkConfig(t, l).Outbounds[1].Settings.FinalRules; rules[0].Action != "block" {
		t.Errorf("without allowed networks private ranges come first: %+v", rules)
	}
}

func TestLink_Validate(t *testing.T) {
	cases := map[string]func(*Link){
		"no direction":      func(l *Link) { l.Send, l.Accept = false, false },
		"bad mode":          func(l *Link) { l.Mode = "both" },
		"bad port":          func(l *Link) { l.Port = 0 },
		"loopback allowed":  func(l *Link) { l.AllowedNetworks = []string{"127.0.0.0/8"} },
		"metadata allowed":  func(l *Link) { l.AllowedNetworks = []string{"169.254.169.254/32"} },
		"everything":        func(l *Link) { l.AllowedNetworks = []string{"0.0.0.0/0"} },
		"not a network":     func(l *Link) { l.AllowedNetworks = []string{"nas"} },
		"dest without port": func(l *Link) { l.Dest = "example.com" },
	}
	for name, breakIt := range cases {
		l := listener(t, true, false)
		l.Index = 1
		if err := l.Validate(); err != nil {
			t.Fatalf("base link invalid: %v", err)
		}
		breakIt(&l)
		if err := l.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestLinks_CreateListDelete(t *testing.T) {
	initDB(t)
	first, err := CreateLink(listener(t, true, false))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CreateLink(listener(t, true, false)); err == nil {
		t.Error("two listeners on one port accepted")
	}
	second, err := CreateLink(NewDialer("nl", first.PeerParams("192.0.2.1")))
	if err != nil {
		t.Fatal(err)
	}
	if first.Index != 1 || second.Index != 2 || second.Interface() != "vless2" ||
		second.LocalAddress() != "10.255.200.5/30" || second.GatewayAddress() != "10.255.200.6" {
		t.Errorf("indexes and addresses: %+v %+v", first, second)
	}
	links, err := ListLinks()
	if err != nil || len(links) != 2 || links[0].PrivateKey != first.PrivateKey {
		t.Fatalf("list = %+v, %v", links, err)
	}
	js, _ := json.Marshal(links)
	for _, secret := range []string{first.PrivateKey, first.UUIDForward, first.UUIDReverse} {
		if strings.Contains(string(js), secret) {
			t.Error("link secret leaked into JSON")
		}
	}
	if err := DeleteLink(first.ID); err != nil {
		t.Fatal(err)
	}
	third, err := CreateLink(listener(t, true, false))
	if err != nil || third.Index != 1 {
		t.Errorf("a freed index must be reused: %+v, %v", third, err)
	}
}

func TestSetUpLinkInterfaces(t *testing.T) {
	initDB(t)
	sender, err := CreateLink(listener(t, true, false))
	if err != nil {
		t.Fatal(err)
	}
	exit := listener(t, false, true)
	exit.Port = 9444
	if _, err := CreateLink(exit); err != nil {
		t.Fatal(err)
	}
	restored := 0
	OnLinksUp(func() { restored++ })
	t.Cleanup(func() { OnLinksUp(nil) })

	var commands []string
	run := func(cmd string) error { commands = append(commands, cmd); return nil }
	setUpLinkInterfaces(run, func(name string) bool { return name == sender.Interface() })

	all := strings.Join(commands, "\n")
	if !strings.Contains(all, "ip addr replace 10.255.200.1/30 dev vless1") || !strings.Contains(all, "ip link set vless1 up") {
		t.Errorf("commands:\n%s", all)
	}
	if strings.Contains(all, "vless2") {
		t.Error("a link that does not send has no interface")
	}
	if restored != 1 {
		t.Errorf("routes restored %d times, want 1", restored)
	}
}
