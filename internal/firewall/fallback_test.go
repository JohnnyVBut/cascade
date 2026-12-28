package firewall

import "testing"

func TestFallbackBlackholeCmd(t *testing.T) {
	want := "ip route replace blackhole default metric 1000 table 1000"
	if got := fallbackBlackholeCmd(1000, false); got != want {
		t.Errorf("got %q", got)
	}
	if got := fallbackBlackholeCmd(1000, true); got != "" {
		t.Errorf("fallbackToDefault rules must keep the default route: %q", got)
	}
}
