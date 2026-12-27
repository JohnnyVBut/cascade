package xray

import (
	"context"
	"os"
	"path/filepath"
)

// Two independent processes: changing clients restarts the client entry, and
// that must not interrupt the links between servers.
var sup, tunnels *Supervisor

// Init prepares the process supervisors. The binary defaults to the one in the
// image and can be overridden with XRAY_BIN.
func Init(dataDir string) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		bin = "/usr/local/bin/xray"
	}
	sup = NewSupervisor(bin, filepath.Join(dataDir, "xray"))
	tunnels = NewSupervisor(bin, filepath.Join(dataDir, "xray-links"))
	tunnels.name = "xray-links"
	tunnels.onStart = func(ctx context.Context) {
		setUpLinkInterfaces(runCommand, func(name string) bool { return waitForInterface(ctx, name) })
	}
}

// Get returns the supervisor of the client entry, or nil before Init.
func Get() *Supervisor { return sup }

// Tunnels returns the supervisor of the server-to-server links, or nil before Init.
func Tunnels() *Supervisor { return tunnels }

// Shutdown stops both processes.
func Shutdown() {
	for _, s := range []*Supervisor{sup, tunnels} {
		if s != nil {
			s.Stop()
		}
	}
}

// Reload brings the process in line with the stored settings and clients.
func Reload() error {
	s, err := GetSettings()
	if err != nil {
		return err
	}
	if !s.Enabled {
		sup.Stop()
		return nil
	}
	clients, err := ListClients()
	if err != nil {
		return err
	}
	config, err := BuildConfig(s, clients)
	if err != nil {
		return err
	}
	return sup.Apply(config)
}
