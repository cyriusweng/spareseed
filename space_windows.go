//go:build windows

package main

import (
	"errors"
	"syscall"
	"unsafe"
)

var (
	procGetDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")
	procGetLogicalDrives   = syscall.NewLazyDLL("kernel32.dll").NewProc("GetLogicalDrives")
)

// freeBytes reports the disk space the current user can still fill at path.
// The syscall package's own wrapper truncates the answer to 32 bits, so call the function directly.
func freeBytes(path string) (uint64, error) {
	ptr, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	ok, _, _ := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&free)),
		uintptr(unsafe.Pointer(&total)),
		uintptr(unsafe.Pointer(&totalFree)),
	)
	if ok == 0 {
		return 0, errors.New("GetDiskFreeSpaceExW failed for " + path)
	}
	return free, nil
}

// driveRoots lists the root folder of every drive that has one, like C:\.
func driveRoots() []string {
	mask, _, _ := procGetLogicalDrives.Call()
	var roots []string
	for i := range 26 {
		if mask&(1<<uint(i)) != 0 {
			roots = append(roots, string(rune('A'+i))+`:\`)
		}
	}
	return roots
}

// extraRoots has no meaning outside Linux.
func extraRoots() []string { return nil }
