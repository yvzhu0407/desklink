//go:build !darwin && !windows

package syswin

import "fmt"

func RequestQuit() bool { return false }

func RunWindow(_, _ string, _, _ int, onBeforeQuit func()) error {
	if onBeforeQuit != nil {
		defer onBeforeQuit()
	}
	return fmt.Errorf("native window unsupported on this platform; use --headless")
}
