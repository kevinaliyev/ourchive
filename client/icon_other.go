//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

// setSmallWindowIcon is Windows-only; other systems take the window icon from the app bundle.
func setSmallWindowIcon(*application.WebviewWindow) {}
