//go:build jhp_embed && cgo && (linux || darwin)

package embed

import "syscall"

// currentThreadID identifies the OS thread a worker is pinned to.
func currentThreadID() uint64 { return uint64(syscall.Gettid()) }
