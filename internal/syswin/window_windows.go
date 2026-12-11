//go:build windows

package syswin

import (
	"fmt"

	"github.com/jchv/go-webview2"
)

var terminateFn func()

func RequestQuit() bool {
	if terminateFn != nil {
		terminateFn()
		return true
	}
	return false
}

func RunWindow(title, url string, width, height int, onBeforeQuit func()) error {
	w := webview2.NewWithOptions(webview2.WebViewOptions{
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  uint(width),
			Height: uint(height),
			Center: true,
		},
	})
	if w == nil {
		return fmt.Errorf("failed to initialize Windows WebView2")
	}
	defer func() {
		if onBeforeQuit != nil {
			onBeforeQuit()
		}
		w.Destroy()
	}()

	w.SetSize(width, height, webview2.HintNone)
	w.Navigate(url)

	terminateFn = func() {
		w.Dispatch(func() {
			w.Terminate()
		})
	}

	w.Run()
	return nil
}
