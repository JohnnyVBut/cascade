package api

import (
	"slices"
	"testing"
)

func TestTcpdumpFilter(t *testing.T) {
	if _, err := tcpdumpFilter("-z /bin/sh -G 1"); err == nil {
		t.Error("options must be refused")
	}
	got, err := tcpdumpFilter("tcp port 443 and len - 4 > 0")
	if err != nil || !slices.Equal(got[:3], []string{"--", "tcp", "port"}) {
		t.Errorf("got %v, %v", got, err)
	}
}
