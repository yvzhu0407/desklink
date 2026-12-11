//go:build windows

package syswin

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync/atomic"
	"unsafe"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"
)

var (
	modUser32   = windows.NewLazySystemDLL("user32.dll")
	modShell32  = windows.NewLazySystemDLL("shell32.dll")
	modKernel32 = windows.NewLazySystemDLL("kernel32.dll")

	procShellNotifyIconW          = modShell32.NewProc("Shell_NotifyIconW")
	procSetWindowLongPtrW         = modUser32.NewProc("SetWindowLongPtrW")
	procCallWindowProcW           = modUser32.NewProc("CallWindowProcW")
	procShowWindow                = modUser32.NewProc("ShowWindow")
	procIsIconic                  = modUser32.NewProc("IsIconic")
	procSetForegroundWindow       = modUser32.NewProc("SetForegroundWindow")
	procDestroyWindow             = modUser32.NewProc("DestroyWindow")
	procPostMessageW              = modUser32.NewProc("PostMessageW")
	procSendMessageW              = modUser32.NewProc("SendMessageW")
	procFindWindowW                = modUser32.NewProc("FindWindowW")
	procRegisterWindowMessageW     = modUser32.NewProc("RegisterWindowMessageW")
	procChangeWindowMessageFilterEx = modUser32.NewProc("ChangeWindowMessageFilterEx")
	procCreatePopupMenu           = modUser32.NewProc("CreatePopupMenu")
	procAppendMenuW               = modUser32.NewProc("AppendMenuW")
	procTrackPopupMenu            = modUser32.NewProc("TrackPopupMenu")
	procDestroyMenu               = modUser32.NewProc("DestroyMenu")
	procGetCursorPos              = modUser32.NewProc("GetCursorPos")
	procCreateIconFromResourceEx  = modUser32.NewProc("CreateIconFromResourceEx")
	procLoadIconW                 = modUser32.NewProc("LoadIconW")
	procGetSystemMetrics          = modUser32.NewProc("GetSystemMetrics")
	procCreateMutexW              = modKernel32.NewProc("CreateMutexW")
)

const (
	gwlpWndProc = ^uintptr(3) // -4

	wmClose         = 0x0010
	wmDestroy       = 0x0002
	wmSetIcon       = 0x0080
	wmContextMenu   = 0x007B
	wmLButtonUp     = 0x0202
	wmLButtonDblClk = 0x0203
	wmRButtonUp     = 0x0205
	wmTrayCallback  = 0x8000 + 42

	swHide    = 0
	swShow    = 5
	swRestore = 9

	iconSmall = 0
	iconBig   = 1

	smCxIcon   = 11
	smCyIcon   = 12
	smCxSmIcon = 49
	smCySmIcon = 50

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004
	nifInfo    = 0x00000010

	niifInfo   = 0x00000001
	niifNoSound = 0x00000010

	mfString    = 0x00000000
	mfSeparator = 0x00000800

	tpmRightButton = 0x0002
	tpmBottomAlign = 0x0020
	tpmReturnCmd   = 0x0100

	menuCmdShow = 1001
	menuCmdQuit = 1002
)

type winPoint struct {
	X int32
	Y int32
}

type notifyIconDataW struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         windows.GUID
	HBalloonIcon     uintptr
}

var (
	terminateFn       func()
	origWndProc       uintptr
	mainHwnd          uintptr
	allowRealClose    atomic.Int32
	trayNID           notifyIconDataW
	msgTaskbarCreated uintptr
	msgShowExisting   uintptr
	shownTrayBalloon  atomic.Int32
	trayWndProcPtr    uintptr
)

func RequestQuit() bool {
	if terminateFn != nil {
		terminateFn()
		return true
	}
	return false
}

// renderBrandIconPNG generates a crisp 64x64 anti-aliased dual-screen DeskLink icon in memory.
func renderBrandIconPNG() []byte {
	const size = 64
	img := image.NewNRGBA(image.Rect(0, 0, size, size))

	// Rounded squircle background (#0071e3 -> #0a84ff gradient) + two overlapping white screen cards
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			fx := float64(x) + 0.5
			fy := float64(y) + 0.5

			// Signed distance to rounded rect [4..60] with radius 14
			cx := math.Max(18, math.Min(46, fx))
			cy := math.Max(18, math.Min(46, fy))
			dist := math.Hypot(fx-cx, fy-cy) - 14.0
			if dist > 0.8 {
				continue
			}
			alpha := 1.0
			if dist > -0.8 {
				alpha = (0.8 - dist) / 1.6
			}

			t := fy / float64(size)
			r := uint8(10*(1-t) + 0*t)
			g := uint8(140*(1-t) + 104*t)
			b := uint8(255*(1-t) + 220*t)

			// Back screen outline (top-right: [24..50, 14..34])
			inBackOuter := fx >= 23 && fx <= 51 && fy >= 14 && fy <= 35
			inBackInner := fx >= 27 && fx <= 47 && fy >= 18 && fy <= 31
			// Front screen solid card (bottom-left: [13..41, 27..49])
			inFront := fx >= 13 && fx <= 41 && fy >= 27 && fy <= 49
			inFrontCut := fx >= 17 && fx <= 37 && fy >= 32 && fy <= 45

			if (inFront && !inFrontCut) || (inBackOuter && !inBackInner && !inFront) {
				r, g, b = 255, 255, 255
			} else if inFrontCut {
				r, g, b = 225, 240, 255
			}

			img.SetNRGBA(x, y, color.NRGBA{R: r, G: g, B: b, A: uint8(alpha * 255)})
		}
	}

	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func createHIconFromPNG(pngBytes []byte, w, h int) uintptr {
	if len(pngBytes) > 0 {
		ico, _, _ := procCreateIconFromResourceEx.Call(
			uintptr(unsafe.Pointer(&pngBytes[0])),
			uintptr(len(pngBytes)),
			1, // TRUE = icon
			0x00030000,
			uintptr(w),
			uintptr(h),
			0,
		)
		if ico != 0 {
			return ico
		}
	}
	fallback, _, _ := procLoadIconW.Call(0, 32512) // IDI_APPLICATION
	return fallback
}

func showAndFocusWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	procShowWindow.Call(hwnd, swShow)
	iconic, _, _ := procIsIconic.Call(hwnd)
	if iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	}
	procSetForegroundWindow.Call(hwnd)
}

func addTrayIcon(hwnd uintptr, hIcon uintptr, tooltip string) {
	trayNID = notifyIconDataW{
		CbSize:           uint32(unsafe.Sizeof(notifyIconDataW{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmTrayCallback,
		HIcon:            hIcon,
	}
	tipUTF16, _ := windows.UTF16FromString(tooltip)
	copy(trayNID.SzTip[:], tipUTF16)
	procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&trayNID)))
}

func removeTrayIcon() {
	if trayNID.HWnd != 0 {
		procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&trayNID)))
		trayNID.HWnd = 0
	}
}

func showTrayMenu(hwnd uintptr) {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	lblOpen, _ := windows.UTF16PtrFromString("打开 DeskLink")
	lblQuit, _ := windows.UTF16PtrFromString("退出程序")
	procAppendMenuW.Call(hMenu, mfString, menuCmdShow, uintptr(unsafe.Pointer(lblOpen)))
	procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	procAppendMenuW.Call(hMenu, mfString, menuCmdQuit, uintptr(unsafe.Pointer(lblQuit)))

	var pt winPoint
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procSetForegroundWindow.Call(hwnd)

	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmReturnCmd|tpmRightButton|tpmBottomAlign,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		hwnd,
		0,
	)
	switch cmd {
	case menuCmdShow:
		showAndFocusWindow(hwnd)
	case menuCmdQuit:
		allowRealClose.Store(1)
		removeTrayIcon()
		procDestroyWindow.Call(hwnd)
	}
}

func traySubclassWndProc(hwnd, msg, wp, lp uintptr) uintptr {
	if msgTaskbarCreated != 0 && msg == msgTaskbarCreated && trayNID.HIcon != 0 {
		procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&trayNID)))
		return 0
	}
	if msgShowExisting != 0 && msg == msgShowExisting {
		showAndFocusWindow(hwnd)
		return 0
	}

	switch msg {
	case wmClose:
		if allowRealClose.Load() == 0 {
			// Hide window to system tray instead of terminating background KVM & port bridge
			procShowWindow.Call(hwnd, swHide)
			if shownTrayBalloon.CompareAndSwap(0, 1) && trayNID.HWnd != 0 {
				infoNID := trayNID
				infoNID.UFlags = nifInfo
				infoNID.DwInfoFlags = niifInfo | niifNoSound
				ttl, _ := windows.UTF16FromString("DeskLink 正在后台运行")
				txt, _ := windows.UTF16FromString("键鼠共享与端口转发保持开启，点击托盘图标可重新打开。")
				copy(infoNID.SzInfoTitle[:], ttl)
				copy(infoNID.SzInfo[:], txt)
				procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&infoNID)))
			}
			return 0
		}
		removeTrayIcon()

	case wmDestroy:
		removeTrayIcon()

	case wmTrayCallback:
		ev := uint32(lp) & 0xFFFF
		switch ev {
		case wmLButtonUp, wmLButtonDblClk:
			showAndFocusWindow(hwnd)
		case wmRButtonUp, wmContextMenu:
			showTrayMenu(hwnd)
		}
		return 0
	}

	r, _, _ := procCallWindowProcW.Call(origWndProc, hwnd, msg, wp, lp)
	return r
}

func ensureSingleInstance(title string) bool {
	showMsgName, _ := windows.UTF16PtrFromString("DeskLinkShowWindowMsg")
	msgShowExisting, _, _ = procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(showMsgName)))

	mtxName, _ := windows.UTF16PtrFromString("Local\\DeskLinkSingleInstanceMutex")
	h, _, err := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(mtxName)))
	if h != 0 && err == windows.ERROR_ALREADY_EXISTS {
		cls, _ := windows.UTF16PtrFromString("webview")
		ttl, _ := windows.UTF16PtrFromString(title)
		existing, _, _ := procFindWindowW.Call(uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(ttl)))
		if existing != 0 && msgShowExisting != 0 {
			procPostMessageW.Call(existing, msgShowExisting, 0, 0)
		}
		return false
	}
	return true
}

func RunWindow(title, url string, width, height int, onBeforeQuit func()) error {
	if !ensureSingleInstance(title) {
		return nil
	}

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  uint(width),
			Height: uint(height),
			IconId: 1,
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("failed to initialize Windows WebView2")
	}
	defer func() {
		removeTrayIcon()
		if onBeforeQuit != nil {
			onBeforeQuit()
		}
	}()

	w.SetSize(width, height, webview2.HintNone)
	w.Navigate(url)

	mainHwnd = uintptr(w.Window())
	if mainHwnd != 0 {
		tbName, _ := windows.UTF16PtrFromString("TaskbarCreated")
		msgTaskbarCreated, _, _ = procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(tbName)))
		if msgShowExisting != 0 {
			procChangeWindowMessageFilterEx.Call(mainHwnd, msgShowExisting, 1, 0)
		}
		if msgTaskbarCreated != 0 {
			procChangeWindowMessageFilterEx.Call(mainHwnd, msgTaskbarCreated, 1, 0)
		}

		pngBytes := renderBrandIconPNG()
		bigW, _, _ := procGetSystemMetrics.Call(smCxIcon)
		bigH, _, _ := procGetSystemMetrics.Call(smCyIcon)
		smW, _, _ := procGetSystemMetrics.Call(smCxSmIcon)
		smH, _, _ := procGetSystemMetrics.Call(smCySmIcon)
		if bigW == 0 {
			bigW, bigH = 32, 32
		}
		if smW == 0 {
			smW, smH = 16, 16
		}
		hIconBig := createHIconFromPNG(pngBytes, int(bigW), int(bigH))
		hIconSmall := createHIconFromPNG(pngBytes, int(smW), int(smH))

		procSendMessageW.Call(mainHwnd, wmSetIcon, iconBig, hIconBig)
		procSendMessageW.Call(mainHwnd, wmSetIcon, iconSmall, hIconSmall)

		if trayWndProcPtr == 0 {
			trayWndProcPtr = windows.NewCallback(traySubclassWndProc)
		}
		origWndProc, _, _ = procSetWindowLongPtrW.Call(mainHwnd, gwlpWndProc, trayWndProcPtr)
		addTrayIcon(mainHwnd, hIconSmall, "DeskLink - 跨屏共享与端口转发")
	}

	terminateFn = func() {
		allowRealClose.Store(1)
		w.Dispatch(func() {
			removeTrayIcon()
			if mainHwnd != 0 {
				procDestroyWindow.Call(mainHwnd)
			} else {
				w.Terminate()
			}
		})
	}

	w.Run()
	return nil
}
