//go:build unix

package buildrunner

import (
	"os/exec"
	"syscall"
)

// killTree makes cancellation stop the command and everything it started.
func killTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
