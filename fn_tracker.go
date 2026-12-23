package main

import "time"

const (
	// fnHoldDelay distinguishes an intentional push-to-talk hold from quick
	// taps (such as macOS Globe/fn IME switching) or fn+key chords (such as
	// fn+Backspace or fn+Arrow) before showing the recording HUD.
	fnHoldDelay = 260 * time.Millisecond

	// fnDoubleTapWindow requires two clean fn taps within this interval to
	// toggle dictation so a single fn click stays free for macOS IME switching.
	fnDoubleTapWindow = 350 * time.Millisecond

	fnKeyCodeLegacy uint16 = 63  // kVK_Function (0x3F)
	fnKeyCodeGlobe  uint16 = 179 // Globe HID keycode (0xB3)
)

type fnKeyCallbacks struct {
	isPTT        func() bool
	isRecording  func() bool
	onToggle     func()
	onHoldArm    func() // optional: starts silent audio pre-buffering on key-down
	onHoldDisarm func() // optional: discards pre-buffer on tap, chord, or reset
	onHoldStart  func()
	onHoldEnd    func()
	afterFunc    func(time.Duration, func()) func()
	nowFunc      func() time.Time
}

// fnKeyTracker turns raw macOS fn/Globe modifier transitions and intervening
// key events into double-tap toggle or push-to-talk dictation actions while
// keeping single fn taps free for IME switching. All methods must be called on
// the main thread.
type fnKeyTracker struct {
	cb fnKeyCallbacks

	down        bool
	chorded     bool
	holdActive  bool
	armed       bool
	pressGen    uint64
	cancelTimer func()
	lastTapAt   time.Time
}

func newFnKeyTracker(cb fnKeyCallbacks) *fnKeyTracker {
	return &fnKeyTracker{cb: cb}
}

func isFnKeyCode(code uint16) bool {
	return code == fnKeyCodeLegacy || code == fnKeyCodeGlobe
}

func (t *fnKeyTracker) now() time.Time {
	if t.cb.nowFunc != nil {
		return t.cb.nowFunc()
	}
	return time.Now()
}

func (t *fnKeyTracker) cancelPendingTimer() {
	if t.cancelTimer != nil {
		t.cancelTimer()
		t.cancelTimer = nil
	}
}

func (t *fnKeyTracker) arm() {
	if t.armed {
		return
	}
	t.armed = true
	if t.cb.onHoldArm != nil {
		t.cb.onHoldArm()
	}
}

func (t *fnKeyTracker) disarm() {
	if !t.armed {
		return
	}
	t.armed = false
	if t.cb.onHoldDisarm != nil {
		t.cb.onHoldDisarm()
	}
}

func (t *fnKeyTracker) reset() {
	t.down = false
	t.chorded = false
	t.holdActive = false
	t.lastTapAt = time.Time{}
	t.pressGen++
	t.cancelPendingTimer()
	t.disarm()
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
			t.disarm()
			if otherMods {
				t.chorded = true
				t.lastTapAt = time.Time{}
				return
			}
			t.chorded = false
			if t.cb.isPTT() && !t.cb.isRecording() {
				t.lastTapAt = time.Time{}
				gen := t.pressGen
				if t.cb.afterFunc != nil {
					t.arm()
					t.cancelTimer = t.cb.afterFunc(fnHoldDelay, func() {
						if !t.down || t.chorded || t.pressGen != gen || !t.cb.isPTT() || t.cb.isRecording() {
							t.disarm()
							return
						}
						t.cancelTimer = nil
						t.armed = false // ownership handed to onHoldStart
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
				t.lastTapAt = time.Time{}
				t.cancelPendingTimer()
				t.disarm()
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
	t.disarm()

	if wasHold {
		t.lastTapAt = time.Time{}
		t.cb.onHoldEnd()
		return
	}
	if wasChorded {
		t.lastTapAt = time.Time{}
		return
	}
	if !t.cb.isPTT() || t.cb.isRecording() {
		now := t.now()
		if !t.lastTapAt.IsZero() && now.Sub(t.lastTapAt) <= fnDoubleTapWindow {
			t.lastTapAt = time.Time{}
			t.cb.onToggle()
		} else {
			t.lastTapAt = now
		}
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
	t.lastTapAt = time.Time{}
	t.cancelPendingTimer()
	t.disarm()
}
