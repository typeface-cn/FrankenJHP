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

// terminate asks the child to exit the way jhp-fpm expects (SIGTERM is what its
// master listens on to stop cluster workers).
func terminate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Signal(syscall.SIGTERM)
}
