//go:build !darwin && !windows

package portscan

func ScanListening(_ map[int]bool) []Item {
	return nil
}
