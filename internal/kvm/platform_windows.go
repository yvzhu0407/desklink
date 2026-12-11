//go:build windows

package kvm

import (
	"bytes"
	"desklink/internal/layout"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modUser32                       = windows.NewLazySystemDLL("user32.dll")
	modKernel32                     = windows.NewLazySystemDLL("kernel32.dll")
	modShell32Kvm                   = windows.NewLazySystemDLL("shell32.dll")
	procSetProcessDpiAwarenessCtx   = modUser32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware          = modUser32.NewProc("SetProcessDPIAware")
	procGetSystemMetrics            = modUser32.NewProc("GetSystemMetrics")
	procSetCursorPos                = modUser32.NewProc("SetCursorPos")
	procSendInput                   = modUser32.NewProc("SendInput")
	procMapVirtualKeyW              = modUser32.NewProc("MapVirtualKeyW")
	procGetClipboardSequenceNumber  = modUser32.NewProc("GetClipboardSequenceNumber")
	procIsClipboardFormatAvailable  = modUser32.NewProc("IsClipboardFormatAvailable")
	procOpenClipboard               = modUser32.NewProc("OpenClipboard")
	procCloseClipboard              = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard              = modUser32.NewProc("EmptyClipboard")
	procGetClipboardData            = modUser32.NewProc("GetClipboardData")
	procSetClipboardData            = modUser32.NewProc("SetClipboardData")
	procGlobalAlloc                 = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree                  = modKernel32.NewProc("GlobalFree")
	procGlobalLock                  = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock                = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize                  = modKernel32.NewProc("GlobalSize")
	procDragQueryFileW              = modShell32Kvm.NewProc("DragQueryFileW")
	procGetModuleHandleW            = modKernel32.NewProc("GetModuleHandleW")
	procCreateCursor                = modUser32.NewProc("CreateCursor")
	procSetCursor                   = modUser32.NewProc("SetCursor")
	procGetCursorPos                = modUser32.NewProc("GetCursorPos")
	procRegisterClassExW            = modUser32.NewProc("RegisterClassExW")
	procCreateWindowExW             = modUser32.NewProc("CreateWindowExW")
	procDefWindowProcW              = modUser32.NewProc("DefWindowProcW")
	procSetLayeredWindowAttributes  = modUser32.NewProc("SetLayeredWindowAttributes")
	procSetWindowPos                = modUser32.NewProc("SetWindowPos")
	procShowWindow                  = modUser32.NewProc("ShowWindow")
	procPostMessageW                = modUser32.NewProc("PostMessageW")
	procSendMessageW                = modUser32.NewProc("SendMessageW")
	procGetMessageW                 = modUser32.NewProc("GetMessageW")
	procTranslateMessage            = modUser32.NewProc("TranslateMessage")
	procDispatchMessageW            = modUser32.NewProc("DispatchMessageW")
	procSetTimer                    = modUser32.NewProc("SetTimer")
	procKillTimer                   = modUser32.NewProc("KillTimer")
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

	cfDib         = 8
	cfUnicodeText = 13
	cfHDrop       = 15
	gmemMoveable  = 0x0002
)

// winInput64 matches Win32 64-bit tagINPUT (exact 40 bytes: 4-byte type + 4-byte pad + 32-byte union).
type winInput64 struct {
	Type uint32
	_    uint32
	Data [32]byte
}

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

func platformGetClipboardFiles(stageDir string) []string {
	hasDrop, _, _ := procIsClipboardFormatAvailable.Call(cfHDrop)
	if hasDrop != 0 {
		r, _, _ := procOpenClipboard.Call(0)
		if r == 0 {
			return nil
		}
		defer procCloseClipboard.Call()

		hDrop, _, _ := procGetClipboardData.Call(cfHDrop)
		if hDrop == 0 {
			return nil
		}
		cnt, _, _ := procDragQueryFileW.Call(hDrop, 0xFFFFFFFF, 0, 0)
		if cnt == 0 || cnt > 64 {
			return nil
		}
		var out []string
		for i := uintptr(0); i < cnt; i++ {
			nChars, _, _ := procDragQueryFileW.Call(hDrop, i, 0, 0)
			if nChars == 0 {
				continue
			}
			buf := make([]uint16, nChars+1)
			procDragQueryFileW.Call(hDrop, i, uintptr(unsafe.Pointer(&buf[0])), nChars+1)
			p := windows.UTF16ToString(buf)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Size() <= 500*1024*1024 {
				out = append(out, p)
			}
		}
		return out
	}

	// Screenshot-to-clipboard support (Win+Shift+S puts CF_DIB without CF_UNICODETEXT)
	hasTxt, _, _ := procIsClipboardFormatAvailable.Call(cfUnicodeText)
	hasDib, _, _ := procIsClipboardFormatAvailable.Call(cfDib)
	if hasTxt == 0 && hasDib != 0 && stageDir != "" {
		if pngPath := saveWinClipboardDIBAsPNG(stageDir); pngPath != "" {
			return []string{pngPath}
		}
	}
	return nil
}

func saveWinClipboardDIBAsPNG(stageDir string) string {
	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		return ""
	}
	defer procCloseClipboard.Call()

	hDib, _, _ := procGetClipboardData.Call(cfDib)
	if hDib == 0 {
		return ""
	}
	memSize, _, _ := procGlobalSize.Call(hDib)
	if memSize < 40 || memSize > 64*1024*1024 {
		return ""
	}
	ptr, _, _ := procGlobalLock.Call(hDib)
	if ptr == 0 {
		return ""
	}
	raw := make([]byte, memSize)
	copy(raw, unsafe.Slice((*byte)(unsafe.Pointer(ptr)), memSize))
	procGlobalUnlock.Call(hDib)

	hdrSize := int(binary.LittleEndian.Uint32(raw[0:4]))
	width := int(int32(binary.LittleEndian.Uint32(raw[4:8])))
	heightSigned := int(int32(binary.LittleEndian.Uint32(raw[8:12])))
	bpp := int(binary.LittleEndian.Uint16(raw[14:16]))
	compression := binary.LittleEndian.Uint32(raw[16:20])

	if hdrSize < 40 || width <= 0 || heightSigned == 0 || (bpp != 32 && bpp != 24) {
		return ""
	}
	topDown := heightSigned < 0
	height := heightSigned
	if height < 0 {
		height = -height
	}
	pixOffset := hdrSize
	// BI_BITFIELDS (3) adds three 4-byte color masks after 40-byte BITMAPINFOHEADER
	if compression == 3 && hdrSize == 40 {
		pixOffset += 12
	}
	bytesPerPx := bpp / 8
	stride := ((width*bytesPerPx + 3) / 4) * 4
	if pixOffset+stride*height > len(raw) {
		return ""
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		srcY := height - 1 - y
		if topDown {
			srcY = y
		}
		row := raw[pixOffset+srcY*stride:]
		for x := 0; x < width; x++ {
			off := x * bytesPerPx
			b := row[off]
			g := row[off+1]
			cr := row[off+2]
			img.SetNRGBA(x, y, color.NRGBA{R: cr, G: g, B: b, A: 255})
		}
	}

	_ = os.MkdirAll(stageDir, 0o755)
	dest := filepath.Join(stageDir, fmt.Sprintf("screenshot_%d.png", time.Now().Unix()))
	var buf bytes.Buffer
	if png.Encode(&buf, img) != nil {
		return ""
	}
	if os.WriteFile(dest, buf.Bytes(), 0o644) != nil {
		return ""
	}
	return dest
}

func platformSetClipboardFiles(paths []string) {
	if len(paths) == 0 {
		return
	}
	var utf16List []uint16
	for _, p := range paths {
		clean := filepath.Clean(p)
		if _, err := os.Stat(clean); err != nil {
			continue
		}
		u, err := syscall.UTF16FromString(clean)
		if err != nil {
			continue
		}
		utf16List = append(utf16List, u...) // includes trailing NUL
	}
	if len(utf16List) == 0 {
		return
	}
	utf16List = append(utf16List, 0) // double NUL terminator

	// DROPFILES header = 20 bytes: pFiles(uint32=20), pt.x(0), pt.y(0), fNC(0), fWide(1)
	totalBytes := 20 + len(utf16List)*2
	hMem, _, _ := procGlobalAlloc.Call(gmemMoveable, uintptr(totalBytes))
	if hMem == 0 {
		return
	}
	ptr, _, _ := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return
	}
	dst := unsafe.Slice((*byte)(unsafe.Pointer(ptr)), totalBytes)
	for i := range dst {
		dst[i] = 0
	}
	binary.LittleEndian.PutUint32(dst[0:4], 20) // pFiles = 20
	binary.LittleEndian.PutUint32(dst[16:20], 1) // fWide = TRUE (UTF-16)
	for i, ch := range utf16List {
		binary.LittleEndian.PutUint16(dst[20+i*2:20+i*2+2], ch)
	}
	procGlobalUnlock.Call(hMem)

	r, _, _ := procOpenClipboard.Call(0)
	if r == 0 {
		procGlobalFree.Call(hMem)
		return
	}
	defer procCloseClipboard.Call()

	procEmptyClipboard.Call()
	res, _, _ := procSetClipboardData.Call(cfHDrop, hMem)
	if res == 0 {
		procGlobalFree.Call(hMem)
	}
}

func platformCheckPermission(_ bool) bool               { return true }
func platformIsCaptureActive() bool                     { return true }
func platformSetCaptureCallbacks(_ captureHandlers)     {}
func platformStartCapture() bool                        { return false }
func platformStopCapture()                              {}
func platformEnterRemote()                             {}
func platformLeaveRemote(_, _ float64)                 {}
func platformConsumeDraggedWindowPID(_, _ float64) int { return 0 }

// ==================== WINDOWS CLIENT CURSOR HIDER ====================

const (
	wsPopup        = 0x80000000
	wsExTopmost    = 0x00000008
	wsExToolWindow = 0x00000080
	wsExLayered    = 0x00080000
	wsExNoActivate = 0x08000000

	lwaAlpha      = 0x00000002
	swHideWin     = 0
	swpNoActivate = 0x0010
	swpShowWindow = 0x0040
	hwndTopmost   = ^uintptr(0) // (HWND)-1

	wmSetCursor = 0x0020
	wmTimer     = 0x0113
	wmUserHide  = 0x0400 + 11
	wmUserShow  = 0x0400 + 12
)

type hiderWndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type hiderMsg struct {
	Hwnd    uintptr
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	PtX     int32
	PtY     int32
}

var (
	hiderOnce   sync.Once
	hiderReady  = make(chan struct{})
	hiderHwnd   atomic.Uintptr
	blankCur    uintptr
	parkedX     int32
	parkedY     int32
	cursorIsHid bool
)

func i32Abs(v int32) int32 {
	if v < 0 {
		return -v
	}
	return v
}

func hiderWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	switch msg {
	case wmSetCursor:
		if blankCur != 0 {
			procSetCursor.Call(blankCur)
			return 1
		}

	case wmUserHide:
		cx := getMetric(smCXScreen) / 2
		cy := getMetric(smCYScreen) / 2
		if cx <= 0 {
			cx = 960
		}
		if cy <= 0 {
			cy = 540
		}
		parkedX, parkedY = cx, cy
		cursorIsHid = true
		procSetWindowPos.Call(
			hwnd,
			hwndTopmost,
			uintptr(cx-4),
			uintptr(cy-4),
			9,
			9,
			swpNoActivate|swpShowWindow,
		)
		procSetCursorPos.Call(uintptr(cx), uintptr(cy))
		if blankCur != 0 {
			procSetCursor.Call(blankCur)
		}
		procSetTimer.Call(hwnd, 1, 250, 0)
		return 0

	case wmUserShow:
		cursorIsHid = false
		procKillTimer.Call(hwnd, 1)
		procShowWindow.Call(hwnd, swHideWin)
		return 0

	case wmTimer:
		if cursorIsHid {
			var pt [2]int32
			procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt[0])))
			// If a physical mouse connected directly to Windows was moved locally, release hider immediately
			if i32Abs(pt[0]-parkedX) > 4 || i32Abs(pt[1]-parkedY) > 4 {
				cursorIsHid = false
				procKillTimer.Call(hwnd, 1)
				procShowWindow.Call(hwnd, swHideWin)
			}
		}
		return 0
	}

	r, _, _ := procDefWindowProcW.Call(hwnd, msg, wp, lp)
	return r
}

func ensureHiderWindow() uintptr {
	hiderOnce.Do(func() {
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()

			hInst, _, _ := procGetModuleHandleW.Call(0)

			// 32x32 transparent monochrome cursor: AND = 0xFF, XOR = 0x00
			var andMask [128]byte
			var xorMask [128]byte
			for i := range andMask {
				andMask[i] = 0xFF
			}
			blankCur, _, _ = procCreateCursor.Call(
				hInst, 0, 0, 32, 32,
				uintptr(unsafe.Pointer(&andMask[0])),
				uintptr(unsafe.Pointer(&xorMask[0])),
			)

			clsName, _ := windows.UTF16PtrFromString("DeskLinkCursorHider")
			wc := hiderWndClassExW{
				CbSize:        uint32(unsafe.Sizeof(hiderWndClassExW{})),
				LpfnWndProc:   windows.NewCallback(hiderWndProc),
				HInstance:     hInst,
				HCursor:       blankCur,
				LpszClassName: clsName,
			}
			procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))

			winTitle, _ := windows.UTF16PtrFromString("")
			hwnd, _, _ := procCreateWindowExW.Call(
				wsExTopmost|wsExToolWindow|wsExLayered|wsExNoActivate,
				uintptr(unsafe.Pointer(clsName)),
				uintptr(unsafe.Pointer(winTitle)),
				wsPopup,
				0, 0, 9, 9,
				0, 0, hInst, 0,
			)
			if hwnd != 0 {
				// Alpha = 1/255: visually imperceptible while still hit-tested by Win32 cursor manager
				procSetLayeredWindowAttributes.Call(hwnd, 0, 1, lwaAlpha)
				hiderHwnd.Store(hwnd)
			}
			close(hiderReady)

			if hwnd == 0 {
				return
			}
			var m hiderMsg
			for {
				ret, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
				if int32(ret) <= 0 {
					return
				}
				procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
				procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
			}
		}()
	})
	<-hiderReady
	return hiderHwnd.Load()
}

func platformSetClientCursorVisible(visible bool) {
	hwnd := ensureHiderWindow()
	if hwnd == 0 {
		return
	}
	if visible {
		procSendMessageW.Call(hwnd, wmUserShow, 0, 0)
	} else {
		procPostMessageW.Call(hwnd, wmUserHide, 0, 0)
	}
}
