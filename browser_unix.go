//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

// openBrowser shows the page in the user's default browser.
func openBrowser(url string) error {
	runner := "xdg-open"
	if runtime.GOOS == "darwin" {
		runner = "open"
	}
	return exec.Command(runner, url).Start()
}

// alert has no window to use here; the terminal already shows the error.
func alert(string) {}
