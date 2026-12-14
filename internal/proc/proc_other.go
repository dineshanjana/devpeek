//go:build !windows

package proc

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// KillTree stops p and every process it started: SIGTERM to all of them
// (children first), then SIGKILL to those still running after 3 seconds.
// The processes stay in the terminal's process group, so Ctrl+C and
// terminal input keep working as without Devpeek.
func KillTree(p *os.Process) {
	if p == nil {
		return
	}
	pids := append(descendants(p.Pid, 0), p.Pid)
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGTERM)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		alive := false
		for _, pid := range pids {
			if syscall.Kill(pid, 0) == nil {
				alive = true
				break
			}
		}
		if !alive {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	for _, pid := range pids {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// descendants lists the children of pid, deepest first, through pgrep
// (Linux and macOS). Without pgrep only pid itself is stopped.
func descendants(pid, depth int) []int {
	if depth > 8 {
		return nil
	}
	out, err := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	if err != nil {
		return nil
	}
	var all []int
	for _, f := range strings.Fields(string(out)) {
		c, err := strconv.Atoi(f)
		if err != nil || c <= 1 {
			continue
		}
		all = append(all, descendants(c, depth+1)...)
		all = append(all, c)
	}
	return all
}
