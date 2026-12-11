//go:build windows

package kvm

import (
	"desklink/internal/layout"
	"encoding/binary"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32                       = windows.NewLazySystemDLL("user32.dll")
	modKernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	procSetProcessDpiAwarenessCtx   = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware          = modUser32.NewProc("SetProcessDPIAware")
	procGetSystemMetrics            = modUser32.NewProc("GetSystemMetrics")
	procSetCursorPos                = modUser32.NewProc("SetCursorPos")
	procSendInput                   = modUser32.NewProc("SendInput")
	procMapVirtualKeyW              = modUser32.NewProc("MapVirtualKeyW")
	procGetClipboardSequenceNumber  = modUser32.NewProc("GetClipboardSequenceNumber")
	procOpenClipboard               = modUser32.NewProc("OpenClipboard")
	procCloseClipboard              = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard              = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData            = modUser32.NewProc("GetClipboardData")
	procSetClipboardData            = modUser32.NewProc("SetClipboardData")
	procGlobalAlloc                 = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree                  = modKernel32.NewProc("GlobalFree")
	procGlobalLock                  = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock                = modKernel32.NewProc("GlobalUnlock")
)

const (
	smXVirtualScreen  = 76
	smYVirtualScreen  = 77
	smCXVirtualScreen = 78
	smCYVirtualScreen = 79
	smCXScreen        = 0
	smCYScreen        = 1

	inputMouse    = 0
	inputKeyboard = 1

	mouseEventFMove        = 0x0001
	mouseEventFLeftDown    = 0x0002
	mouseEventFLeftUp      = 0x0004
	mouseEventFRightDown   = 0x0008
	mouseEventFRightUp     = 0x0010
	mouseEventFMiddleDown  = 0x0020
	mouseEventFMiddleUp    = 0x0040
	mouseEventFXDown       = 0x0080
	mouseEventFXUp         = 0x0100
	mouseEventFWheel       = 0x0800
	mouseEventFHWheel      = 0x1000
	mouseEventFVirtualDesk = 0x4000
	mouseEventFAbsolute    = 0x8000

	xButton1 = 0x0001
	xButton2 = 0x0002

	keyEventFExtendedKey = 0x0001
	keyEventFKeyUp       = 0x0002

	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// winInput64 matches Win32 64-bit tagINPUT (exact 40 bytes: 4-byte type + 4-byte pad + 32-byte union).
type winInput64 struct {
	Type uint32
	_    uint32
	Data [32]byte
}

type captureHandlers struct {
	onLocalMouse   func(x, y, dx, dy float64)
	onRemoteDelta  func(dx, dy float64)
	onRemoteButton func(btn uint8, down bool)
	onRemoteWheel  func(dy, dx int16)
	onRemoteKey    func(macKeyCode uint16, down bool)
	onEscape       func()
}

var (
	winInjectMu    sync.Mutex
	heldButtons    = make(map[uint8]bool)
	heldKeys       = make(map[uint16]bool) // vk -> extended
)

func init() {
	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	neg4 := ^uintptr(3)
	if err := procSetProcessDpiAwarenessCtx.Find(); err == nil {
		r, _, _ := procSetProcessDpiAwarenessCtx.Call(neg4)
		if r != 0 {
			return
		}
	}
	if err := procSetProcessDPIAware.Find(); err == nil {
		_, _, _ = procSetProcessDPIAware.Call()
	}
}

func getMetric(idx int) int32 {
	r, _, _ := procGetSystemMetrics.Call(uintptr(idx))
	return int32(r)
}

func platformVirtualBounds() layout.Rect {
	vw := getMetric(smCXVirtualScreen)
	vh := getMetric(smCYVirtualScreen)
	vx := getMetric(smXVirtualScreen)
	vy := getMetric(smYVirtualScreen)
	if vw <= 0 || vh <= 0 {
		vw = getMetric(smCXScreen)
		vh = getMetric(smCYScreen)
		vx = 0
		vy = 0
	}
	if vw <= 0 {
		vw = 1920
	}
	if vh <= 0 {
		vh = 1080
	}
	return layout.Rect{
		X: float64(vx),
		Y: float64(vy),
		W: float64(vw),
		H: float64(vh),
	}
}

func platformGetDisplays() []layout.Display {
	b := platformVirtualBounds()
	return []layout.Display{{
		ID:   1,
		Main: true,
		X:    b.X,
		Y:    b.Y,
		W:    b.W,
		H:    b.H,
	}}
}

func sendWinInput(inp *winInput64) {
	_, _, _ = procSendInput.Call(
		1,
		uintptr(unsafe.Pointer(inp)),
		unsafe.Sizeof(*inp),
	)
}

func buildMouseInput(dx, dy int32, mouseData, flags uint32) winInput64 {
	var in winInput64
	in.Type = inputMouse
	binary.LittleEndian.PutUint32(in.Data[0:4], uint32(dx))
	binary.LittleEndian.PutUint32(in.Data[4:8], uint32(dy))
	binary.LittleEndian.PutUint32(in.Data[8:12], mouseData)
	binary.LittleEndian.PutUint32(in.Data[12:16], flags)
	return in
}

func buildKeyInput(vk, scan uint16, flags uint32) winInput64 {
	var in winInput64
	in.Type = inputKeyboard
	binary.LittleEndian.PutUint16(in.Data[0:2], vk)
	binary.LittleEndian.PutUint16(in.Data[2:4], scan)
	binary.LittleEndian.PutUint32(in.Data[4:8], flags)
	return in
}

func platformInjectMouseAbs(x, y int32) {
	b := platformVirtualBounds()
	vw := int64(b.W)
	vh := int64(b.H)
	if vw <= 1 || vh <= 1 {
		return
	}
	cx := int64(x)
	cy := int64(y)
	if cx < 0 {
		cx = 0
	} else if cx >= vw {
		cx = vw - 1
	}
	if cy < 0 {
		cy = 0
	} else if cy >= vh {
		cy = vh - 1
	}
	procSetCursorPos.Call(uintptr(int32(b.X)+int32(cx)), uintptr(int32(b.Y)+int32(cy)))
	absX := int32(((cx * 65536) + 32768) / vw)
	absY := int32(((cy * 65536) + 32768) / vh)
	inp := buildMouseInput(absX, absY, 0, mouseEventFMove|mouseEventFAbsolute|mouseEventFVirtualDesk)
	sendWinInput(&inp)
}

func platformInjectMouseButton(btn uint8, down bool) {
	var flags, data uint32
	switch btn {
	case MouseBtnLeft:
		if down {
			flags = mouseEventFLeftDown
		} else {
			flags = mouseEventFLeftUp
		}
	case MouseBtnRight:
		if down {
			flags = mouseEventFRightDown
		} else {
			flags = mouseEventFRightUp
		}
	case MouseBtnMiddle:
		if down {
			flags = mouseEventFMiddleDown
		} else {
			flags = mouseEventFMiddleUp
		}
	case MouseBtnBack:
		data = xButton1
		if down {
			flags = mouseEventFXDown
		} else {
			flags = mouseEventFXUp
		}
	case MouseBtnForward:
		data = xButton2
		if down {
			flags = mouseEventFXDown
		} else {
			flags = mouseEventFXUp
		}
	default:
		return
	}

	winInjectMu.Lock()
	if down {
		heldButtons[btn] = true
	} else {
		delete(heldButtons, btn)
	}
	winInjectMu.Unlock()

	inp := buildMouseInput(0, 0, data, flags)
	sendWinInput(&inp)
}

func platformInjectMouseWheel(dy, dx int16) {
	if dy != 0 {
		inp := buildMouseInput(0, 0, uint32(int32(dy)), mouseEventFWheel)
		sendWinInput(&inp)
	}
	if dx != 0 {
		inp := buildMouseInput(0, 0, uint32(int32(dx)), mouseEventFHWheel)
		sendWinInput(&inp)
	}
}

func platformInjectKey(vk uint16, down, extended bool) {
	if vk == 0 {
		return
	}
	scanRet, _, _ := procMapVirtualKeyW.Call(uintptr(vk), 0)
	var flags uint32
	if extended {
		flags |= keyEventFExtendedKey
	}
	if !down {
		flags |= keyEventFKeyUp
	}

	winInjectMu.Lock()
	if down {
		heldKeys[vk] = extended
	} else {
		delete(heldKeys, vk)
	}
	winInjectMu.Unlock()

	inp := buildKeyInput(vk, uint16(scanRet), flags)
	sendWinInput(&inp)
}

func platformReleaseAllInjected() {
	winInjectMu.Lock()
	btns := make([]uint8, 0, len(heldButtons))
	for b := range heldButtons {
		btns = append(btns, b)
	}
	keys := make(map[uint16]bool, len(heldKeys))
	for k, ext := range heldKeys {
		keys[k] = ext
	}
	heldButtons = make(map[uint8]bool)
	heldKeys = make(map[uint16]bool)
	winInjectMu.Unlock()

	for _, b := range btns {
		platformInjectMouseButton(b, false)
	}
	for vk, ext := range keys {
		platformInjectKey(vk, false, ext)
	}
}

func platformClipboardSeq() int64 {
	r, _, _ := procGetClipboardSequenceNumber.Call()
	return int64(r)
}

func platformGetClipboard() string {
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return ""
	}
	defer procCloseClipboard.Call()

	hData, _, _ := procGetClipboardData.Call(cfUnicodeText)
	if hData == 0 {
		return ""
	}
	ptr, _, _ := procGlobalLock.Call(hData)
	if ptr == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(hData)

	return windows.UTF16PtrToString((*uint16)(unsafe.Pointer(ptr)))
}

func platformSetClipboard(text string) {
	if text == "" {
		return
	}
	utf16, err := syscall.UTF16FromString(text)
	if err != nil {
		return
	}
	byteLen := uintptr(len(utf16) * 2)
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, byteLen)
	if hMem == 0 {
		return
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return
	}
	dst := unsafe.Slice((*uint16)(unsafe.Pointer(ptr)), len(utf16))
	copy(dst, utf16)
	procGlobalUnlock.Call(hMem)

	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	res, _, _ := procSetClipboardData.Call(cfUnicodeText, hMem)
	if res == 0 {
		procGlobalFree.Call(hMem)
	}
}

func platformCheckPermission(_ bool) bool               { return true }
func platformIsCaptureActive() bool                     { return true }
func platformSetCaptureCallbacks(_ captureHandlers)     {}
func platformStartCapture() bool                        { return false }
func platformStopCapture()                              {}
func platformEnterRemote()                              {}
func platformLeaveRemote(_, _ float64)                  {}
