//go:build windows

package syswin

import (
	"os/exec"
	"syscall"
)

const createNoWindow = 0x08000000

func OpenURL(target string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
	return cmd.Start()
}

func RevealPath(target string, isFile bool) error {
	if isFile {
		return exec.Command("explorer.exe", "/select,", target).Start()
	}
	return exec.Command("explorer.exe", target).Start()
}
