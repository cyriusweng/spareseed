//go:build !windows && !darwin

package main

// Start the keeper at login: a systemd user unit, enabled with systemctl.

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

const unitName = "spareseed.service"

func autostartFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "systemd", "user", unitName)
}

func enableAutostart(exe string) error {
	unit := fmt.Sprintf("[Unit]\nDescription=spareseed keeper\n\n[Service]\nExecStart=\"%s\" --background\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n", exe)
	if err := os.MkdirAll(filepath.Dir(autostartFile()), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(autostartFile(), []byte(unit), 0o600); err != nil {
		return err
	}
	if out, err := exec.Command("systemctl", "--user", "enable", unitName).CombinedOutput(); err != nil {
		return fmt.Errorf("自启配置写好了，但启用没成功：%v（%s）", err, out)
	}
	return nil
}

func disableAutostart() error {
	_, _ = exec.Command("systemctl", "--user", "disable", unitName).CombinedOutput()
	if err := os.Remove(autostartFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
