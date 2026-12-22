//go:build darwin

package main

import (
	"sync/atomic"
	"time"

	"github.com/ebitengine/purego"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/permissionflow"
)

var pasteRestoreSeq atomic.Uint64

// pasteText writes text to the clipboard and simulates Cmd+V into the
// frontmost app. Callers should hide the recorder panel first so keyboard
// focus has returned to the user's app.
func pasteText(text string, restore bool) bool {
	prev, err := mygo.Clipboard.Read()
	hasPrev := err == nil && len(prev.Items()) > 0

	mygo.Clipboard.WriteText(text)

	seq := pasteRestoreSeq.Add(1)
	if !permissionflow.Allowed(permissionflow.Accessibility) || !sendPaste() {
		return false
	}

	if restore && hasPrev {
		go func() {
			time.Sleep(700 * time.Millisecond)
			if pasteRestoreSeq.Load() != seq {
				return
			}
			if mygo.Clipboard.ReadText() == text {
				_ = mygo.Clipboard.Write(prev)
			}
		}()
	}
	return true
}

// Send ⌘V directly so pasting doesn't also require Automation access to System Events.
func sendPaste() bool {
	lib, err := purego.Dlopen("/System/Library/Frameworks/CoreGraphics.framework/CoreGraphics", purego.RTLD_LAZY)
	if err != nil {
		return false
	}
	defer func() { _ = purego.Dlclose(lib) }()
	var create func(uintptr, uint16, bool) uintptr
	var flags func(uintptr, uint64)
	var post func(uint32, uintptr)
	var release func(uintptr)
	purego.RegisterLibFunc(&create, lib, "CGEventCreateKeyboardEvent")
	purego.RegisterLibFunc(&flags, lib, "CGEventSetFlags")
	purego.RegisterLibFunc(&post, lib, "CGEventPost")
	purego.RegisterLibFunc(&release, purego.RTLD_DEFAULT, "CFRelease")
	down := create(0, 9, true)
	if down == 0 {
		return false
	}
	defer release(down)
	up := create(0, 9, false)
	if up == 0 {
		return false
	}
	defer release(up)
	for _, ev := range []uintptr{down, up} {
		flags(ev, 1<<20) // kCGEventFlagMaskCommand
		post(0, ev)
	}
	return true
}
