package main

import "time"

const (
	// fnHoldDelay distinguishes an intentional push-to-talk hold from quick
	// accidental taps or fn+key chords (such as fn+Backspace or fn+Arrow)
	// before taking focus for the recording HUD.
	fnHoldDelay = 120 * time.Millisecond

	fnKeyCodeLegacy uint16 = 63  // kVK_Function (0x3F)
	fnKeyCodeGlobe  uint16 = 179 // Globe HID keycode (0xB3)
)

type fnKeyCallbacks struct {
	isPTT       func() bool
	isRecording func() bool
	onToggle    func()
	onHoldStart func()
	onHoldEnd   func()
	afterFunc   func(time.Duration, func()) func()
}

// fnKeyTracker turns raw macOS fn/Globe modifier transitions and intervening
// key events into toggle or push-to-talk dictation actions. All methods must
// be called on the main thread.
type fnKeyTracker struct {
	cb fnKeyCallbacks

	down        bool
	chorded     bool
	holdActive  bool
	pressGen    uint64
	cancelTimer func()
}

func newFnKeyTracker(cb fnKeyCallbacks) *fnKeyTracker {
	return &fnKeyTracker{cb: cb}
}

func isFnKeyCode(code uint16) bool {
	return code == fnKeyCodeLegacy || code == fnKeyCodeGlobe
}

func (t *fnKeyTracker) cancelPendingTimer() {
	if t.cancelTimer != nil {
		t.cancelTimer()
		t.cancelTimer = nil
	}
}

func (t *fnKeyTracker) reset() {
	t.down = false
	t.chorded = false
	t.holdActive = false
	t.pressGen++
	t.cancelPendingTimer()
}

// handleFlags processes an NSEventTypeFlagsChanged event.
// fnDown is true when NSEventModifierFlagFunction is set.
// otherMods is true when Shift, Control, Option, or Command is set.
func (t *fnKeyTracker) handleFlags(keyCode uint16, fnDown bool, otherMods bool) {
	if fnDown {
		if !t.down {
			t.down = true
			t.pressGen++
			t.cancelPendingTimer()
			if otherMods {
				t.chorded = true
				return
			}
			t.chorded = false
			if t.cb.isPTT() && !t.cb.isRecording() {
				gen := t.pressGen
				if t.cb.afterFunc != nil {
					t.cancelTimer = t.cb.afterFunc(fnHoldDelay, func() {
						if !t.down || t.chorded || t.pressGen != gen || !t.cb.isPTT() || t.cb.isRecording() {
							return
						}
						t.cancelTimer = nil
						t.holdActive = true
						t.cb.onHoldStart()
					})
				}
			}
			return
		}

		// fn was already considered down.
		if otherMods {
			if !t.holdActive {
				t.chorded = true
				t.cancelPendingTimer()
			}
			return
		}
		if isFnKeyCode(keyCode) {
			// A previous fn release event was lost; recover cleanly and treat
			// this as a fresh fn press.
			if t.holdActive {
				t.holdActive = false
				t.cb.onHoldEnd()
			}
			t.reset()
			t.handleFlags(keyCode, true, false)
		}
		return
	}

	// fnDown == false
	if !t.down {
		return
	}
	wasHold := t.holdActive
	wasChorded := t.chorded
	t.down = false
	t.chorded = false
	t.holdActive = false
	t.pressGen++
	t.cancelPendingTimer()

	if wasHold {
		t.cb.onHoldEnd()
		return
	}
	if wasChorded {
		return
	}
	if !t.cb.isPTT() || t.cb.isRecording() {
		t.cb.onToggle()
	}
}

// handleOtherKey records that a non-modifier or media key was pressed while
// fn is held, marking the gesture as a chord (e.g. fn+Left, fn+Backspace,
// fn+F1) so it will not trigger dictation.
func (t *fnKeyTracker) handleOtherKey() {
	if !t.down || t.holdActive {
		return
	}
	t.chorded = true
	t.cancelPendingTimer()
}
