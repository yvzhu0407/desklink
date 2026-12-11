//go:build !darwin && !windows

package kvm

import "desklink/internal/layout"

type captureHandlers struct {
	onLocalMouse    func(x, y, dx, dy float64, isDrag bool)
	onRemoteDelta   func(dx, dy float64)
	onRemoteButton  func(btn uint8, down bool)
	onRemoteWheel   func(dy, dx int16)
	onRemoteKey     func(macKeyCode uint16, down bool)
	onEscape        func()
	onHotkeyHandoff func()
}

func platformCheckPermission(_ bool) bool               { return true }
func platformIsCaptureActive() bool                     { return false }
func platformSetCaptureCallbacks(_ captureHandlers)     {}
func platformStartCapture() bool                        { return false }
func platformStopCapture()                              {}
func platformEnterRemote()                              {}
func platformLeaveRemote(_, _ float64)                  {}
func platformConsumeDraggedWindowPID(_, _ float64) int  { return 0 }
func platformVirtualBounds() layout.Rect                { return layout.Rect{W: 1920, H: 1080} }
func platformGetDisplays() []layout.Display {
	return []layout.Display{{ID: 1, Main: true, W: 1920, H: 1080}}
}
func platformClipboardSeq() int64                       { return 0 }
func platformGetClipboard() string                      { return "" }
func platformSetClipboard(_ string)                     {}
func platformGetClipboardFiles(_ string) []string       { return nil }
func platformSetClipboardFiles(_ []string)              {}
func platformInjectMouseAbs(_, _ int32)                 {}
func platformInjectMouseButton(_ uint8, _ bool)         {}
func platformInjectMouseWheel(_, _ int16)               {}
func platformInjectKey(_ uint16, _, _ bool)             {}
func platformReleaseAllInjected()                       {}
func platformSetClientCursorVisible(_ bool)             {}
