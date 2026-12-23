package main

import (
	"errors"
	"fmt"
	"io"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"
	"golang.org/x/sys/unix"
)

const (
	nsEventTypeKeyDown       uint64 = 10
	nsEventTypeFlagsChanged  uint64 = 12
	nsEventTypeSystemDefined uint64 = 14

	nsEventMaskKeyDown       uint64 = 1 << nsEventTypeKeyDown
	nsEventMaskFlagsChanged  uint64 = 1 << nsEventTypeFlagsChanged
	nsEventMaskSystemDefined uint64 = 1 << nsEventTypeSystemDefined

	nsEventModifierFlagShift    uint64 = 1 << 17
	nsEventModifierFlagControl  uint64 = 1 << 18
	nsEventModifierFlagOption   uint64 = 1 << 19
	nsEventModifierFlagCommand  uint64 = 1 << 20
	nsEventModifierFlagFunction uint64 = 1 << 23

	nsEventOtherModsMask = nsEventModifierFlagShift | nsEventModifierFlagControl | nsEventModifierFlagOption | nsEventModifierFlagCommand

	nxSubtypeAuxControlButtons int16 = 8
)

var (
	appKitOnce sync.Once
	appKitErr  error

	nsEventClass     objc.ID
	selAddGlobalMon  objc.SEL
	selAddLocalMon   objc.SEL
	selRemoveMon     objc.SEL
	selRetain        objc.SEL
	selRelease       objc.SEL
	selType          objc.SEL
	selModifierFlags objc.SEL
	selKeyCode       objc.SEL
	selSubtype       objc.SEL

	fnMsgAddMonitor    func(objc.ID, objc.SEL, uint64, objc.Block) objc.ID
	fnMsgRemoveMonitor func(objc.ID, objc.SEL, objc.ID)
	fnMsgRetain        func(objc.ID, objc.SEL) objc.ID
	fnMsgRelease       func(objc.ID, objc.SEL)
	fnMsgUint64        func(objc.ID, objc.SEL) uint64
	fnMsgUint16        func(objc.ID, objc.SEL) uint16
	fnMsgInt16         func(objc.ID, objc.SEL) int16
	fnPoolPush         uintptr
	fnPoolPop          uintptr
)

func loadAppKitFn() error {
	appKitOnce.Do(func() {
		if _, err := purego.Dlopen("/System/Library/Frameworks/AppKit.framework/AppKit", purego.RTLD_LAZY|purego.RTLD_GLOBAL); err != nil {
			appKitErr = fmt.Errorf("load AppKit: %w", err)
			return
		}
		libObjC, err := purego.Dlopen("/usr/lib/libobjc.A.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
		if err != nil {
			appKitErr = fmt.Errorf("load libobjc: %w", err)
			return
		}
		msgSend, err := purego.Dlsym(libObjC, "objc_msgSend")
		if err != nil {
			appKitErr = fmt.Errorf("resolve objc_msgSend: %w", err)
			return
		}
		fnPoolPush, _ = purego.Dlsym(libObjC, "objc_autoreleasePoolPush")
		fnPoolPop, _ = purego.Dlsym(libObjC, "objc_autoreleasePoolPop")

		purego.RegisterFunc(&fnMsgAddMonitor, msgSend)
		purego.RegisterFunc(&fnMsgRemoveMonitor, msgSend)
		purego.RegisterFunc(&fnMsgRetain, msgSend)
		purego.RegisterFunc(&fnMsgRelease, msgSend)
		purego.RegisterFunc(&fnMsgUint64, msgSend)
		purego.RegisterFunc(&fnMsgUint16, msgSend)
		purego.RegisterFunc(&fnMsgInt16, msgSend)

		nsEventClass = objc.ID(objc.GetClass("NSEvent"))
		if nsEventClass == 0 {
			appKitErr = errors.New("NSEvent class unavailable")
			return
		}
		selAddGlobalMon = objc.RegisterName("addGlobalMonitorForEventsMatchingMask:handler:")
		selAddLocalMon = objc.RegisterName("addLocalMonitorForEventsMatchingMask:handler:")
		selRemoveMon = objc.RegisterName("removeMonitor:")
		selRetain = objc.RegisterName("retain")
		selRelease = objc.RegisterName("release")
		selType = objc.RegisterName("type")
		selModifierFlags = objc.RegisterName("modifierFlags")
		selKeyCode = objc.RegisterName("keyCode")
		selSubtype = objc.RegisterName("subtype")
	})
	return appKitErr
}

func withFnPool(fn func()) {
	if fnPoolPush == 0 || fnPoolPop == 0 {
		fn()
		return
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p, _, _ := purego.SyscallN(fnPoolPush)
	defer purego.SyscallN(fnPoolPop, p)
	fn()
}

func systemVersion() string {
	v, _ := unix.Sysctl("kern.osproductversion")
	return v
}

func fnKeySupported() bool { return true }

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

type fnMonitor struct {
	monitors []objc.ID
}

func (m *fnMonitor) Close() error {
	if len(m.monitors) == 0 {
		return nil
	}
	withFnPool(func() {
		for _, mon := range m.monitors {
			if mon != 0 {
				fnMsgRemoveMonitor(nsEventClass, selRemoveMon, mon)
				fnMsgRelease(mon, selRelease)
			}
		}
	})
	m.monitors = nil
	return nil
}

func dispatchFnNSEvent(tracker *fnKeyTracker, event objc.ID) {
	if tracker == nil || event == 0 {
		return
	}
	switch fnMsgUint64(event, selType) {
	case nsEventTypeFlagsChanged:
		flags := fnMsgUint64(event, selModifierFlags)
		keyCode := fnMsgUint16(event, selKeyCode)
		tracker.handleFlags(
			keyCode,
			flags&nsEventModifierFlagFunction != 0,
			flags&nsEventOtherModsMask != 0,
		)
	case nsEventTypeKeyDown:
		tracker.handleOtherKey()
	case nsEventTypeSystemDefined:
		if fnMsgInt16(event, selSubtype) == nxSubtypeAuxControlButtons {
			tracker.handleOtherKey()
		}
	}
}

// installFnMonitor attaches global and local AppKit NSEvent monitors to track
// the macOS fn/Globe key for both toggle and push-to-talk modes. FlagsChanged
// and KeyDown/SystemDefined are registered on separate global monitors so that
// modifier monitoring continues even if the system filters global keyDown events.
func installFnMonitor(tracker *fnKeyTracker) (io.Closer, error) {
	if err := loadAppKitFn(); err != nil {
		return nil, err
	}
	var mons []objc.ID
	withFnPool(func() {
		globalBlk := objc.NewBlock(func(_ objc.Block, event objc.ID) {
			dispatchFnNSEvent(tracker, event)
		})
		defer globalBlk.Release()

		localBlk := objc.NewBlock(func(_ objc.Block, event objc.ID) objc.ID {
			dispatchFnNSEvent(tracker, event)
			return event
		})
		defer localBlk.Release()

		for _, mask := range []uint64{
			nsEventMaskFlagsChanged,
			nsEventMaskKeyDown | nsEventMaskSystemDefined,
		} {
			if mon := fnMsgAddMonitor(nsEventClass, selAddGlobalMon, mask, globalBlk); mon != 0 {
				fnMsgRetain(mon, selRetain)
				mons = append(mons, mon)
			}
		}
		if mon := fnMsgAddMonitor(nsEventClass, selAddLocalMon, nsEventMaskFlagsChanged|nsEventMaskKeyDown|nsEventMaskSystemDefined, localBlk); mon != 0 {
			fnMsgRetain(mon, selRetain)
			mons = append(mons, mon)
		}
	})
	if len(mons) == 0 {
		return nil, errors.New("install fn key monitor failed")
	}
	return &fnMonitor{monitors: mons}, nil
}
