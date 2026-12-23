//go:build windows

package main

import (
	"os/exec"
	"syscall"
	"unsafe"
)

var procMessageBoxW = syscall.NewLazyDLL("user32.dll").NewProc("MessageBoxW")

// openBrowser shows the page in the user's default browser.
func openBrowser(url string) error {
	return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}

// alert shows a message box, for errors that happen before the page can open. The Windows build
// has no console window, so without this an early error would be invisible.
func alert(text string) {
	caption, _ := syscall.UTF16PtrFromString("spareseed")
	body, _ := syscall.UTF16PtrFromString(text)
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(caption)), 0x10)
}
