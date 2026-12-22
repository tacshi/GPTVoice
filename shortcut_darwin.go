package main

import (
	"fmt"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

func systemVersion() string {
	v, _ := unix.Sysctl("kern.osproductversion")
	return v
}

// MyGo registers our sole Carbon hotkey and handles presses only. Its
// matching release arrives on the same application event target.
func installRelease(onRelease func()) error {
	lib, err := purego.Dlopen("/System/Library/Frameworks/Carbon.framework/Carbon", purego.RTLD_LAZY)
	if err != nil {
		return err
	}
	var target func() uintptr
	var install func(uintptr, uintptr, uint32, *[2]uint32, uintptr, *uintptr) int32
	var parameter func(uintptr, uint32, uint32, uintptr, uintptr, uintptr, *[2]uint32) int32
	purego.RegisterLibFunc(&target, lib, "GetApplicationEventTarget")
	purego.RegisterLibFunc(&install, lib, "InstallEventHandler")
	purego.RegisterLibFunc(&parameter, lib, "GetEventParameter")
	handler := purego.NewCallback(func(_, event, _ uintptr) int32 {
		var id [2]uint32
		// kEventParamDirectObject, typeEventHotKeyID, 'MyGo'
		if parameter(event, 0x2d2d2d2d, 0x686b6964, 0, 8, 0, &id) != 0 || id[0] != 0x4d79476f {
			return -9874
		}
		onRelease()
		return 0
	})
	spec := [2]uint32{0x6b657962, 6} // kEventClassKeyboard, kEventHotKeyReleased
	var ref uintptr
	if status := install(target(), handler, 1, &spec, 0, &ref); status != 0 {
		return fmt.Errorf("install Carbon release handler: %d", status)
	}
	return nil
}
