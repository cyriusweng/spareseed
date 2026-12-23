//go:build windows

package main

import "syscall"

// processExists reports whether a process with this PID is alive.
// os.Process.Signal on Windows would terminate the process, so ask the system instead.
func processExists(pid int) bool {
	const processQueryLimitedInformation = 0x1000
	handle, err := syscall.OpenProcess(processQueryLimitedInformation, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(handle)
	return true
}
