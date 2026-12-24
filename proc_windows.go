//go:build windows

package frankenjhp

import (
	"os/exec"
	"syscall"
)

// sysProcAttr keeps the child in FrankenJHP's console group so taskkill-style
// cleanup from the parent works, while still hiding no window state.
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// terminate on Windows has no SIGTERM: TerminateProcess is the honest option,
// and jhp-fpm's FastCGI listener dies with the process anyway.
func terminate(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// killProcess: Windows has no signal to escalate to, so the last resort is the
// same as the first.
func killProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
