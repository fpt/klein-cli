//go:build unix

package sandbox

import (
	"os/exec"
	"syscall"
)

// ownGroup runs cmd in its own process group and returns what kills the group.
// Killing the shell alone would leave its children running.
func ownGroup(cmd *exec.Cmd) (kill func()) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill = func() {
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	cmd.Cancel = func() error { kill(); return nil }
	return kill
}
