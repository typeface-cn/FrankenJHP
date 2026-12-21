//go:build jhp_embed && cgo && windows

package embed

import "syscall"

var procGetCurrentThreadID = syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentThreadId")

// currentThreadID identifies the OS thread a worker is pinned to.
func currentThreadID() uint64 {
	id, _, _ := procGetCurrentThreadID.Call()
	return uint64(id)
}
