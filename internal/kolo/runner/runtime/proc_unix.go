//go:build unix

package runtime

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the process in a session of its own, which also
// makes it its own process group, so a stop reaches everything it started
// (MCP servers with commands, shells). A new session has no controlling
// terminal: a runtime host runs in a Belfry terminal (0179), and a CLI in
// a background group of that terminal's session was stopped (SIGTTOU or
// SIGTTIN) the moment it touched the tty (0189).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func killGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, sig); err != nil {
		return cmd.Process.Signal(sig)
	}
	return nil
}
