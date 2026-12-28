//go:build unix

package handlers

import (
	"os/exec"
	"syscall"
)

// configureSandboxCmd puts bwrap in its own process group and kills the
// whole group on cancellation. The sandboxed command left the group via
// --new-session, so --die-with-parent (see runSandboxed) takes it down
// with bwrap.
func configureSandboxCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}
