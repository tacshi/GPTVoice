package main

import (
	"testing"

	"github.com/ebitengine/purego"
)

// Deliver a Carbon event to this process only, without posting any keystrokes.
func TestCarbonRelease(t *testing.T) {
	lib, err := purego.Dlopen("/System/Library/Frameworks/Carbon.framework/Carbon", purego.RTLD_LAZY)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = purego.Dlclose(lib) }()
	var create func(uintptr, uint32, uint32, float64, uint32, *uintptr) int32
	var set func(uintptr, uint32, uint32, uintptr, *[2]uint32) int32
	var dispatch func(uintptr, uintptr) int32
	var target func() uintptr
	var release func(uintptr)
	purego.RegisterLibFunc(&create, lib, "CreateEvent")
	purego.RegisterLibFunc(&release, lib, "ReleaseEvent")
	purego.RegisterLibFunc(&set, lib, "SetEventParameter")
	purego.RegisterLibFunc(&dispatch, lib, "SendEventToEventTarget")
	purego.RegisterLibFunc(&target, lib, "GetApplicationEventTarget")
	called := false
	if err := installRelease(func() { called = true }); err != nil {
		t.Fatal(err)
	}
	var event uintptr
	if status := create(0, 0x6b657962, 6, 0, 0, &event); status != 0 {
		t.Fatal(status)
	}
	defer release(event)
	id := [2]uint32{0x4d79476f, 1}
	if status := set(event, 0x2d2d2d2d, 0x686b6964, 8, &id); status != 0 {
		t.Fatal(status)
	}
	if status := dispatch(event, target()); status != 0 || !called {
		t.Fatalf("release status %d, called %v", status, called)
	}
}
