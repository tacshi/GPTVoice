//go:build !darwin

package main

import (
	"errors"

	"github.com/egoist/mygo"
)

// pasteText on other platforms only copies; simulating Cmd+V needs a
// per-platform implementation that is not written yet.
func pasteText(text string, restore bool) bool {
	mygo.Clipboard.WriteText(text)
	return false
}

func systemVersion() string       { return "" }
func installRelease(func()) error { return errors.New("push-to-talk requires macOS") }
