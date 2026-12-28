package firewall

import "testing"

func TestLinkFallbackCmd(t *testing.T) {
	want := "ip route replace blackhole default metric 1000 table 1000"
	if got := linkFallbackCmd("vless1", 1000, false, false); got != want {
		t.Errorf("got %q", got)
	}
	if got := linkFallbackCmd("vless1", 1000, true, false); got != "" {
		t.Errorf("fallbackToDefault rules must keep the default route: %q", got)
	}
	if got := linkFallbackCmd("wg10", 1000, false, true); got == "" {
		t.Error("a client exit must be protected on any gateway")
	}
	if got := linkFallbackCmd("wg10", 1000, false, false); got != "" {
		t.Errorf("only link interfaces need it: %q", got)
	}
}
