//go:build windows

package handlers

import "os/exec"

// configureSandboxCmd is a stub on Windows: the bubblewrap sandbox is not
// supported there and server startup refuses --bwrap (see CheckBwrap), so
// this never runs in production. If a sandboxed command somehow starts
// anyway, cancellation at least kills the direct child.
func configureSandboxCmd(cmd *exec.Cmd) {
	cmd.Cancel = func() error { return cmd.Process.Kill() }
}
