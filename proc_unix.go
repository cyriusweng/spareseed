//go:build !windows

package main

import (
	"os"
	"syscall"
)

// processExists reports whether a process with this PID is alive.
// Signal 0 checks for the process without sending anything.
func processExists(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return proc.Signal(syscall.Signal(0)) == nil
}
