//go:build !linux

package gateway

import "syscall"

// Policy routing is Linux-only; other systems are used for development.
const probePathsSupported = false

func socketMark(int) func(syscall.RawConn) error { return nil }
