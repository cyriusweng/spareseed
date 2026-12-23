//go:build darwin

package main

// Start the keeper at login: a LaunchAgent in the user's library. Deleting the file is all it
// takes to undo.

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const agentLabel = "github.cyriusweng.spareseed"

func autostartFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "LaunchAgents", agentLabel+".plist")
}

func enableAutostart(exe string) error {
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
    <string>%s</string>
    <string>--background</string>
  </array>
  <key>RunAtLoad</key>
  <true/>
</dict>
</plist>
`, agentLabel, strings.ReplaceAll(exe, "&", "&amp;"))
	if err := os.MkdirAll(filepath.Dir(autostartFile()), 0o700); err != nil {
		return err
	}
	return os.WriteFile(autostartFile(), []byte(plist), 0o600)
}

func disableAutostart() error {
	if err := os.Remove(autostartFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
