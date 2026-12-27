//go:build !linux

package xray

import "os/exec"

// setDeathSignal is Linux-only; other systems are used for development.
func setDeathSignal(*exec.Cmd) {}
