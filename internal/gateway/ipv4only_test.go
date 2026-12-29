package gateway

import (
	"context"
	"net"
	"testing"
)

func TestIPv4Only(t *testing.T) {
	var got string
	dial := ipv4Only(func(_ context.Context, network, _ string) (net.Conn, error) {
		got = network
		return nil, nil
	})
	if _, err := dial(context.Background(), "tcp", "example.com:443"); err != nil || got != "tcp4" {
		t.Errorf("network = %q, err = %v; want tcp4", got, err)
	}
}
