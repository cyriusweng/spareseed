//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
)

// freeBytes reports the disk space an ordinary user can still fill at path.
func freeBytes(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), nil
}

// extraRoots lists other places where a big data disk usually appears on a Linux desktop.
func extraRoots() []string {
	var roots []string
	for _, pattern := range []string{"/mnt/*", "/media/*/*", "/run/media/*/*"} {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			if info, err := os.Stat(m); err == nil && info.IsDir() {
				roots = append(roots, m)
			}
		}
	}
	return roots
}

// driveRoots has no meaning outside Windows.
func driveRoots() []string { return nil }
