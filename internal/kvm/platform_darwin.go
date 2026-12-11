//go:build darwin

package kvm

/*
#cgo CFLAGS: -x objective-c
#cgo LDFLAGS: -framework Cocoa -framework CoreGraphics -framework ApplicationServices -framework IOKit
#include <stdlib.h>
#include "darwin_kvm.h"
*/
import "C"

import (
	"desklink/internal/layout"
	"strings"
	"sync"
	"unsafe"
)

type captureHandlers struct {
	onLocalMouse    func(x, y, dx, dy float64, isDrag bool)
	onRemoteDelta   func(dx, dy float64)
	onRemoteButton  func(btn uint8, down bool)
	onRemoteWheel   func(dy, dx int16)
	onRemoteKey     func(macKeyCode uint16, down bool)
	onEscape        func()
	onHotkeyHandoff func()
}

var (
	darwinMu       sync.RWMutex
	darwinHandlers captureHandlers
)

//export goDarwinLocalMouse
func goDarwinLocalMouse(x, y, dx, dy C.double, isDrag C.int) {
	darwinMu.RLock()
	fn := darwinHandlers.onLocalMouse
	darwinMu.RUnlock()
	if fn != nil {
		fn(float64(x), float64(y), float64(dx), float64(dy), isDrag != 0)
	}
}

//export goDarwinRemoteDelta
func goDarwinRemoteDelta(dx, dy C.double) {
	darwinMu.RLock()
	fn := darwinHandlers.onRemoteDelta
	darwinMu.RUnlock()
	if fn != nil {
		fn(float64(dx), float64(dy))
	}
}

//export goDarwinRemoteButton
func goDarwinRemoteButton(btn, down C.int) {
	darwinMu.RLock()
	fn := darwinHandlers.onRemoteButton
	darwinMu.RUnlock()
	if fn != nil {
		fn(uint8(btn), down != 0)
	}
}

//export goDarwinRemoteWheel
func goDarwinRemoteWheel(dy, dx C.int) {
	darwinMu.RLock()
	fn := darwinHandlers.onRemoteWheel
	darwinMu.RUnlock()
	if fn != nil {
		fn(int16(dy), int16(dx))
	}
}

//export goDarwinRemoteKey
func goDarwinRemoteKey(keyCode, down C.int) {
	darwinMu.RLock()
	fn := darwinHandlers.onRemoteKey
	darwinMu.RUnlock()
	if fn != nil {
		fn(uint16(keyCode), down != 0)
	}
}

//export goDarwinEscapeRemote
func goDarwinEscapeRemote() {
	darwinMu.RLock()
	fn := darwinHandlers.onEscape
	darwinMu.RUnlock()
	if fn != nil {
		fn()
	}
}

//export goDarwinHotkeyHandoff
func goDarwinHotkeyHandoff() {
	darwinMu.RLock()
	fn := darwinHandlers.onHotkeyHandoff
	darwinMu.RUnlock()
	if fn != nil {
		go fn()
	}
}

func platformConsumeDraggedWindowPID(seamX, seamY float64) int {
	return int(C.darwinConsumeWindowDragHandoff(C.double(seamX), C.double(seamY)))
}

func platformCheckPermission(prompt bool) bool {
	p := C.int(0)
	if prompt {
		p = 1
	}
	return C.darwinIsTrusted(p) != 0
}

func platformIsCaptureActive() bool {
	return C.darwinIsTapActive() != 0
}

func platformSetCaptureCallbacks(h captureHandlers) {
	darwinMu.Lock()
	darwinHandlers = h
	darwinMu.Unlock()
}

func platformStartCapture() bool {
	return C.darwinStartTap() != 0
}

func platformStopCapture() {
	C.darwinStopTap()
}

func platformEnterRemote() {
	C.darwinEnterRemote()
}

func platformLeaveRemote(hostX, hostY float64) {
	C.darwinLeaveRemote(C.double(hostX), C.double(hostY))
}

func platformVirtualBounds() layout.Rect {
	var x, y, w, h C.double
	C.darwinVirtualBounds(&x, &y, &w, &h)
	return layout.Rect{
		X: float64(x),
		Y: float64(y),
		W: float64(w),
		H: float64(h),
	}
}

func platformGetDisplays() []layout.Display {
	var buf [16]C.dl_display_t
	n := int(C.darwinGetDisplays(&buf[0], 16))
	out := make([]layout.Display, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, layout.Display{
			ID:   int(buf[i].id),
			Main: buf[i].isMain != 0,
			X:    float64(buf[i].x),
			Y:    float64(buf[i].y),
			W:    float64(buf[i].w),
			H:    float64(buf[i].h),
		})
	}
	return out
}

func platformClipboardSeq() int64 {
	return int64(C.darwinPasteboardSeq())
}

func platformGetClipboard() string {
	ptr := C.darwinGetPasteboardText()
	if ptr == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(ptr))
	return C.GoString(ptr)
}

func platformSetClipboard(text string) {
	if text == "" {
		return
	}
	cs := C.CString(text)
	defer C.free(unsafe.Pointer(cs))
	C.darwinSetPasteboardText(cs)
}

func platformGetClipboardFiles(stageDir string) []string {
	cs := C.CString(stageDir)
	defer C.free(unsafe.Pointer(cs))
	ptr := C.darwinGetPasteboardFiles(cs)
	if ptr == nil {
		return nil
	}
	defer C.free(unsafe.Pointer(ptr))
	raw := C.GoString(ptr)
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		p := strings.TrimSpace(line)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func platformSetClipboardFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	joined := strings.Join(paths, "\n")
	cs := C.CString(joined)
	defer C.free(unsafe.Pointer(cs))
	C.darwinSetPasteboardFiles(cs)
}

func platformInjectMouseAbs(x, y int32) {
	b := platformVirtualBounds()
	C.darwinInjectMouseAbs(C.double(b.X)+C.double(x), C.double(b.Y)+C.double(y))
}

func platformInjectMouseButton(_ uint8, _ bool) {}
func platformInjectMouseWheel(_, _ int16)       {}
func platformInjectKey(_ uint16, _, _ bool)     {}
func platformReleaseAllInjected()               {}
func platformSetClientCursorVisible(_ bool)     {}
