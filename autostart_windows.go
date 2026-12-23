//go:build windows

package main

// Start the keeper at login: a small script in the user's Startup folder. Deleting the file is
// all it takes to undo.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func autostartFile() string {
	base := os.Getenv("APPDATA")
	if base == "" {
		base, _ = os.UserHomeDir()
		base = filepath.Join(base, "AppData", "Roaming")
	}
	return filepath.Join(base, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "spareseed.cmd")
}

func enableAutostart(exe string) error {
	script := fmt.Sprintf("@echo off\r\nstart \"\" \"%s\" --background\r\n", exe)
	if err := os.MkdirAll(filepath.Dir(autostartFile()), 0o700); err != nil {
		return err
	}
	return os.WriteFile(autostartFile(), []byte(script), 0o600)
}

func disableAutostart() error {
	if err := os.Remove(autostartFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
