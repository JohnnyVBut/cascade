package gateway

import "testing"

func TestHostRouteCmd(t *testing.T) {
	cases := []struct{ ip, dev, want string }{
		{"10.60.0.2", "wg12", "ip route replace 10.60.0.2/32 dev wg12"},
		{"10.60.0.2", "awg0", "ip route replace 10.60.0.2/32 dev awg0"},
		{"192.0.2.1", "ens3", ""},
		{"", "wg12", ""},
		{"10.60.0.2", "", ""},
	}
	for _, c := range cases {
		if got := hostRouteCmd(c.ip, c.dev); got != c.want {
			t.Errorf("hostRouteCmd(%q, %q) = %q, want %q", c.ip, c.dev, got, c.want)
		}
	}
}
