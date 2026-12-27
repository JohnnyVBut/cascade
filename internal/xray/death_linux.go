package xray

import (
	"os/exec"
	"syscall"
)

// setDeathSignal makes the kernel kill Xray if Cascade dies without stopping it.
func setDeathSignal(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
}
