//go:build !windows

package main

import "github.com/wailsapp/wails/v3/pkg/application"

func allowForegroundHandoff() {}

func flashUntilFocused(*application.WebviewWindow) {}
