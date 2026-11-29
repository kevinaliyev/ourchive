//go:build windows

package main

import (
	"syscall"
	"unsafe"

	"github.com/wailsapp/wails/v3/pkg/application"
)

var user32 = syscall.NewLazyDLL("user32.dll")

// allowForegroundHandoff lets the running copy of the app take the foreground.
//
// An ourchive:// link from the browser starts a second copy, which Windows lets come to the
// front because the browser (the foreground app) started it. That copy only forwards the link to
// the running one and exits, and the running one isn't allowed to steal the foreground, so its
// window would stay behind the browser. Passing the right on before the handoff fixes that. It's
// harmless in the first copy.
func allowForegroundHandoff() {
	const asfwAny = ^uintptr(0) // ASFW_ANY
	_, _, _ = user32.NewProc("AllowSetForegroundWindow").Call(asfwAny)
}

// flashUntilFocused flashes the taskbar button until the window is in front, as a visible
// fallback when Windows still refuses to bring it forward. It stops on its own once focused.
func flashUntilFocused(w *application.WebviewWindow) {
	hwnd := uintptr(w.NativeWindow())
	if hwnd == 0 {
		return
	}
	const (
		flashwTray        = 0x2
		flashwTimerNoFG   = 0xC
		flashCountForever = 0
	)
	type flashwinfo struct {
		cbSize    uint32
		hwnd      uintptr
		dwFlags   uint32
		uCount    uint32
		dwTimeout uint32
	}
	fi := flashwinfo{hwnd: hwnd, dwFlags: flashwTray | flashwTimerNoFG, uCount: flashCountForever}
	fi.cbSize = uint32(unsafe.Sizeof(fi))
	_, _, _ = user32.NewProc("FlashWindowEx").Call(uintptr(unsafe.Pointer(&fi)))
}
