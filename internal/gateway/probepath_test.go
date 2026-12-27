package gateway

import (
	"errors"
	"strings"
	"testing"
)

type fakeIP struct {
	rules    string
	commands []string
	failOn   string
}

func (f *fakeIP) exec(cmd string) (string, error) {
	f.commands = append(f.commands, cmd)
	if f.failOn != "" && strings.HasPrefix(cmd, f.failOn) {
		return "", errors.New("failed")
	}
	if cmd == "ip rule show" {
		return f.rules, nil
	}
	return "", nil
}

func (f *fakeIP) ran(cmd string) int {
	n := 0
	for _, c := range f.commands {
		if c == cmd {
			n++
		}
	}
	return n
}

func newFakePaths(f *fakeIP) *probePaths {
	p := newProbePaths()
	p.exec = f.exec
	return p
}

func TestProbePaths_RouteMatchesGatewayType(t *testing.T) {
	f := &fakeIP{}
	p := newFakePaths(f)
	stop := make(chan struct{})

	wg, err := p.prepare(Gateway{ID: "a", Interface: "wg10", GatewayIP: "10.0.0.2"}, stop)
	if err != nil {
		t.Fatal(err)
	}
	eth, err := p.prepare(Gateway{ID: "b", Interface: "eth1", GatewayIP: "192.0.2.1"}, stop)
	if err != nil {
		t.Fatal(err)
	}
	if wg != probeMarkBase || eth != probeMarkBase+1 {
		t.Fatalf("marks = %d, %d", wg, eth)
	}
	for _, want := range []string{
		"ip route replace default dev wg10 table 20000",
		"ip route replace default via 192.0.2.1 dev eth1 onlink table 20001",
		"ip rule add fwmark 20000 lookup 20000 priority 500",
	} {
		if f.ran(want) != 1 {
			t.Errorf("missing %q in %q", want, f.commands)
		}
	}
}

func TestProbePaths_RefreshesRouteButAddsRuleOnce(t *testing.T) {
	f := &fakeIP{}
	p := newFakePaths(f)
	stop := make(chan struct{})
	gw := Gateway{ID: "a", Interface: "wg10"}
	if _, err := p.prepare(gw, stop); err != nil {
		t.Fatal(err)
	}
	f.rules = "500:\tfrom all fwmark 0x4e20 lookup 20000"
	if _, err := p.prepare(gw, stop); err != nil {
		t.Fatal(err)
	}
	if got := f.ran("ip route replace default dev wg10 table 20000"); got != 2 {
		t.Errorf("route installed %d times, want 2", got)
	}
	if got := f.ran("ip rule add fwmark 20000 lookup 20000 priority 500"); got != 1 {
		t.Errorf("rule added %d times, want 1", got)
	}
}

func TestProbePaths_ReleaseAndStoppedProbe(t *testing.T) {
	f := &fakeIP{}
	p := newFakePaths(f)
	stop := make(chan struct{})
	gw := Gateway{ID: "a", Interface: "wg10"}
	if _, err := p.prepare(gw, stop); err != nil {
		t.Fatal(err)
	}
	close(stop)
	p.release("a")
	p.release("a")
	if f.ran("ip rule del fwmark 20000 lookup 20000 priority 500") != 1 || f.ran("ip route flush table 20000") != 1 {
		t.Errorf("commands = %q", f.commands)
	}
	before := len(f.commands)
	if _, err := p.prepare(gw, stop); err == nil || len(f.commands) != before {
		t.Error("a probe running after stop must not touch the system")
	}
}

func TestProbePaths_FlushesOnlyOwnStaleRules(t *testing.T) {
	f := &fakeIP{rules: "0:\tfrom all lookup local\n" +
		"500:\tfrom all fwmark 0x4e25 lookup 20005\n" +
		"500:\tfrom all fwmark 0x64 lookup 100\n" +
		"1020:\tfrom all fwmark 0x3e8 lookup 1000\n"}
	p := newFakePaths(f)
	if _, err := p.prepare(Gateway{ID: "a", Interface: "wg10"}, make(chan struct{})); err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, c := range f.commands {
		if strings.HasPrefix(c, "ip rule del") {
			deleted = append(deleted, c)
		}
	}
	if len(deleted) != 1 || deleted[0] != "ip rule del fwmark 20005 lookup 20005 priority 500" {
		t.Errorf("deleted = %q", deleted)
	}
}

func TestProbePaths_RouteFailureIsAnError(t *testing.T) {
	f := &fakeIP{failOn: "ip route replace"}
	p := newFakePaths(f)
	if _, err := p.prepare(Gateway{ID: "a", Interface: "wg10"}, make(chan struct{})); err == nil {
		t.Fatal("want error, so that the probe fails instead of using another path")
	}
}
