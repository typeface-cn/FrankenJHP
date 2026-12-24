//go:build !windows

package frankenjhp

import (
	"os/exec"
	"syscall"
)

// sysProcAttr puts the runtime in its own process group so a Ctrl-C aimed at
// FrankenJHP does not race with our orderly shutdown.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// terminate asks the runtime to exit. The signal goes to the whole process
// group, because `jhp-fpm -w N` forks workers: signalling only the master leaves
// them holding the inherited listener, our stdout/stderr pipes and the socket
// path, so the site keeps answering after FrankenJHP is gone.
func terminate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM); err != nil {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	return nil
}

// killProcess is the last resort after the grace period: SIGKILL to the group,
// not just the master, for the same reason.
func killProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}
