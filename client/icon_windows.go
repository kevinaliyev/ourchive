//go:build windows

package main

import (
	"syscall"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// setSmallWindowIcon gives the title bar the small icon drawn for it (16, 20 or 24 px at the
// window's DPI) from the exe's icon resource. Wails sets only the large icon, which Windows would
// shrink for the title bar and blur. See scripts/appicon.
func setSmallWindowIcon(w *application.WebviewWindow) {
	hwnd := uintptr(w.NativeWindow())
	if hwnd == 0 {
		return
	}
	const (
		appIconID  = 3 // the icon group Wails' syso embeds
		imageIcon  = 1
		smCxSmIcon = 49
		wmSetIcon  = 0x0080
		iconSmall  = 0
	)
	user32 := syscall.NewLazyDLL("user32.dll")
	instance, _, _ := syscall.NewLazyDLL("kernel32.dll").NewProc("GetModuleHandleW").Call(0)
	size := uintptr(0)
	if p := user32.NewProc("GetDpiForWindow"); p.Find() == nil {
		if dpi, _, _ := p.Call(hwnd); dpi != 0 {
			if q := user32.NewProc("GetSystemMetricsForDpi"); q.Find() == nil {
				size, _, _ = q.Call(smCxSmIcon, dpi)
			}
		}
	}
	if size == 0 {
		size, _, _ = user32.NewProc("GetSystemMetrics").Call(smCxSmIcon)
	}
	icon, _, _ := user32.NewProc("LoadImageW").Call(instance, appIconID, imageIcon, size, size, 0)
	if icon != 0 {
		_, _, _ = user32.NewProc("SendMessageW").Call(hwnd, wmSetIcon, iconSmall, icon)
	}
}
