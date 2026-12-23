package main

import (
	"testing"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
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

func TestFnMonitorInstallAndClose(t *testing.T) {
	tracker := newFnKeyTracker(fnKeyCallbacks{
		isPTT:       func() bool { return false },
		isRecording: func() bool { return false },
		onToggle:    func() {},
		onHoldStart: func() {},
		onHoldEnd:   func() {},
	})
	mon, err := installFnMonitor(tracker)
	if err != nil {
		t.Fatalf("installFnMonitor: %v", err)
	}
	if err := mon.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Closing a second time must be a safe no-op.
	if err := mon.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

func TestFnNSEventDispatch(t *testing.T) {
	if err := loadAppKitFn(); err != nil {
		t.Fatal(err)
	}
	libObjC, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	msgSend, err := purego.Dlsym(libObjC, "objc_msgSend")
	if err != nil {
		t.Fatal(err)
	}
	type nsPoint struct{ X, Y float64 }
	var makeKeyEvent func(cls objc.ID, sel objc.SEL, typ uint64, loc nsPoint, flags uint64, ts float64, wn int, ctx, chars, charsIgn objc.ID, rep bool, keyCode uint16) objc.ID
	var makeOtherEvent func(cls objc.ID, sel objc.SEL, typ uint64, loc nsPoint, flags uint64, ts float64, wn int, ctx objc.ID, subtype int16, d1, d2 int) objc.ID
	purego.RegisterFunc(&makeKeyEvent, msgSend)
	purego.RegisterFunc(&makeOtherEvent, msgSend)

	selKeyEv := objc.RegisterName("keyEventWithType:location:modifierFlags:timestamp:windowNumber:context:characters:charactersIgnoringModifiers:isARepeat:keyCode:")
	selOtherEv := objc.RegisterName("otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:")
	nsStr := objc.ID(objc.GetClass("NSString")).Send(objc.RegisterName("string"))

	toggles := 0
	tracker := newFnKeyTracker(fnKeyCallbacks{
		isPTT:       func() bool { return false },
		isRecording: func() bool { return false },
		onToggle:    func() { toggles++ },
		onHoldStart: func() {},
		onHoldEnd:   func() {},
	})

	withFnPool(func() {
		fnDown := makeKeyEvent(nsEventClass, selKeyEv, nsEventTypeFlagsChanged, nsPoint{}, nsEventModifierFlagFunction, 0, 0, 0, nsStr, nsStr, false, fnKeyCodeLegacy)
		fnUp := makeKeyEvent(nsEventClass, selKeyEv, nsEventTypeFlagsChanged, nsPoint{}, 0, 0, 0, 0, nsStr, nsStr, false, fnKeyCodeLegacy)
		otherKey := makeKeyEvent(nsEventClass, selKeyEv, nsEventTypeKeyDown, nsPoint{}, nsEventModifierFlagFunction, 0, 0, 0, nsStr, nsStr, false, 51) // Backspace
		mediaKey := makeOtherEvent(nsEventClass, selOtherEv, nsEventTypeSystemDefined, nsPoint{}, 0, 0, 0, 0, nxSubtypeAuxControlButtons, 0, 0)
		unrelatedSys := makeOtherEvent(nsEventClass, selOtherEv, nsEventTypeSystemDefined, nsPoint{}, 0, 0, 0, 0, 0, 0, 0)

		// 1. Clean fn double-tap toggles (single tap stays free for IME switching).
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, fnUp)
		if toggles != 0 {
			t.Fatalf("single tap toggles = %d, want 0", toggles)
		}
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, fnUp)
		if toggles != 1 {
			t.Fatalf("clean double-tap toggles = %d, want 1", toggles)
		}

		// 2. fn + Backspace chord must not toggle.
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, fnUp)
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, otherKey)
		dispatchFnNSEvent(tracker, fnUp)
		if toggles != 1 {
			t.Fatalf("fn+Backspace toggles = %d, want 1", toggles)
		}

		// 3. fn + media key (SystemDefined subtype 8) must not toggle.
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, fnUp)
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, mediaKey)
		dispatchFnNSEvent(tracker, fnUp)
		if toggles != 1 {
			t.Fatalf("fn+media toggles = %d, want 1", toggles)
		}

		// 4. Unrelated SystemDefined subtype 0 does not cancel a clean fn double-tap.
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, unrelatedSys)
		dispatchFnNSEvent(tracker, fnUp)
		dispatchFnNSEvent(tracker, fnDown)
		dispatchFnNSEvent(tracker, unrelatedSys)
		dispatchFnNSEvent(tracker, fnUp)
		if toggles != 2 {
			t.Fatalf("unrelated SystemDefined double-tap toggles = %d, want 2", toggles)
		}
	})
}
