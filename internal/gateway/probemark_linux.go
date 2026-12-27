package gateway

import "syscall"

const probePathsSupported = true

// socketMark sets SO_MARK, which needs CAP_NET_ADMIN.
func socketMark(mark int) func(syscall.RawConn) error {
	return func(c syscall.RawConn) error {
		var setErr error
		if err := c.Control(func(fd uintptr) {
			setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_MARK, mark)
		}); err != nil {
			return err
		}
		return setErr
	}
}
