//go:build !windows

package agentrun

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcAttrs puts the agent in its own process group so killTree can stop
// the shells and MCP servers it starts.
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(p *os.Process) {
	if p == nil {
		return
	}
	if syscall.Kill(-p.Pid, syscall.SIGKILL) != nil {
		_ = p.Kill()
	}
}
