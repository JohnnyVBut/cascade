package xray

import (
	"os"
	"path/filepath"
)

var sup *Supervisor

// Init prepares the process supervisor. The binary defaults to the one in the
// image and can be overridden with XRAY_BIN.
func Init(dataDir string) {
	bin := os.Getenv("XRAY_BIN")
	if bin == "" {
		bin = "/usr/local/bin/xray"
	}
	sup = NewSupervisor(bin, filepath.Join(dataDir, "xray"))
}

// Get returns the supervisor, or nil before Init.
func Get() *Supervisor { return sup }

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
