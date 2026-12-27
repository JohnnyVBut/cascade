package xray

import (
	"context"
	"fmt"
	"log"
	"net"
	"sync"
	"time"

	"github.com/JohnnyVBut/cascade/internal/util"
)

var (
	linksUpMu sync.Mutex
	linksUp   func()
)

// OnLinksUp registers what to restore once the link interfaces are configured.
func OnLinksUp(fn func()) {
	linksUpMu.Lock()
	defer linksUpMu.Unlock()
	linksUp = fn
}

// ReloadLinks brings the link process in line with the stored links.
func ReloadLinks() error {
	links, err := ListLinks()
	if err != nil {
		return err
	}
	enabled := 0
	for _, l := range links {
		if l.Enabled {
			enabled++
		}
	}
	if enabled == 0 {
		tunnels.Stop()
		return nil
	}
	config, err := BuildLinkConfig(links)
	if err != nil {
		return err
	}
	return tunnels.Apply(config)
}

func runCommand(cmd string) error {
	_, err := util.Exec(cmd, 10*time.Second, false)
	return err
}

// waitForInterface waits for Xray to create the device, unless ctx ends first.
func waitForInterface(ctx context.Context, name string) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for {
		if _, err := net.InterfaceByName(name); err == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// setUpLinkInterfaces gives every sending link's TUN device its address and lets
// the server forward through it. Xray creates the device and nothing else.
func setUpLinkInterfaces(run func(string) error, wait func(string) bool) {
	links, err := ListLinks()
	if err != nil {
		log.Printf("xray-links: %v", err)
		return
	}
	configured := 0
	for _, l := range links {
		if !l.Enabled || !l.Send {
			continue
		}
		iface := l.Interface()
		if !wait(iface) {
			log.Printf("xray-links: %s did not appear", iface)
			continue
		}
		commands := []string{
			fmt.Sprintf("ip addr replace %s dev %s", l.LocalAddress(), iface),
			fmt.Sprintf("ip link set %s up", iface),
			// Hosts with Docker drop forwarded packets by default.
			fmt.Sprintf("iptables-nft -C FORWARD -i %[1]s -j ACCEPT 2>/dev/null || iptables-nft -I FORWARD 1 -i %[1]s -j ACCEPT", iface),
			fmt.Sprintf("iptables-nft -C FORWARD -o %[1]s -j ACCEPT 2>/dev/null || iptables-nft -I FORWARD 1 -o %[1]s -j ACCEPT", iface),
		}
		for _, cmd := range commands {
			if err := run(cmd); err != nil {
				log.Printf("xray-links: %s: %v", iface, err)
			}
		}
		configured++
	}

	linksUpMu.Lock()
	restore := linksUp
	linksUpMu.Unlock()
	if configured > 0 && restore != nil {
		restore()
	}
}
