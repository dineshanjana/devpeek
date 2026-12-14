//go:build windows

package agentrun

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const createNoWindow = 0x08000000

// setProcAttrs keeps agent processes (and the shells they start) from
// opening console windows.
func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// killTree stops a process and everything it started (node starts the
// agent, the agent starts shells and MCP servers).
func killTree(p *os.Process) {
	if p == nil {
		return
	}
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(p.Pid))
	setProcAttrs(k)
	if k.Run() != nil {
		_ = p.Kill()
	}
}
