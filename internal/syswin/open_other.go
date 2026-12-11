//go:build !windows

package syswin

import (
	"os/exec"
	"runtime"
)

func OpenURL(target string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", target).Start()
	}
	return exec.Command("xdg-open", target).Start()
}

func RevealPath(target string, isFile bool) error {
	if runtime.GOOS == "darwin" {
		if isFile {
			return exec.Command("open", "-R", target).Start()
		}
		return exec.Command("open", target).Start()
	}
	return exec.Command("xdg-open", target).Start()
}
