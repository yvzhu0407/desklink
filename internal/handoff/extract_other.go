//go:build !darwin

package handoff

import "fmt"

func CaptureActiveWindow(_ int, _ bool) (Payload, error) {
	return Payload{}, fmt.Errorf("window capture only supported on macOS host")
}
