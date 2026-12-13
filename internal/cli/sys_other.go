//go:build !windows

package cli

import (
	"os/exec"
	"syscall"
)

func enableVT() bool { return true }

// detach makes the daemon independent of the terminal that started it.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
