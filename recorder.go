package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type panelMode string

const (
	modeIdle         panelMode = "idle"
	modeRecording    panelMode = "recording"
	modeTranscribing panelMode = "transcribing"
	modeRefining     panelMode = "refining"
	modeCopied       panelMode = "copied"
	modeError        panelMode = "error"
)

func isProcessingMode(m panelMode) bool {
	return m == modeTranscribing || m == modeRefining
}

const (
	waveBins         = 48
	panelRecW        = 460
	panelRecH        = 86
	panelRecStreamH  = 132
	panelTransW      = 252
	panelTransH      = 56
	panelStreamProcW = 460
	panelStreamProcH = 104
	panelResultW     = 456
	panelResultH     = 68
	panelCopyW       = 206
	panelCopyH       = 52

	minRecordingDur = 250 * time.Millisecond
)

var (
	hudPillStyle = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Radius(28),
		s.Background(s.RGBA(18, 20, 26, 0.86)),
		s.BorderWidth(1),
		s.BorderColor(s.RGBA(255, 255, 255, 0.14)),
		s.PaddingX(18),
		s.PaddingY(11),
		s.Justify(s.Center),
		s.Gap(5),
	)
	hudRowStyle = s.Of(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Gap(12),
	)
	hudTimerStyle = s.Of(
		s.FontSize(14),
		s.FontWeight(s.Medium),
		s.FontFeatures("tnum"),
		s.TextColor(s.RGBA(235, 240, 248, 0.92)),
		s.NoShrink(true),
	)
	hudHintStyle = s.Of(
		s.FontSize(12),
		s.TextColor(s.RGBA(205, 215, 230, 0.94)),
		s.TextAlign(s.Center),
		s.Width(s.Fill),
	)
	hudBodyStyle = s.Of(
		s.FontSize(13.5),
		s.LineHeight(1.35),
		s.TextColor(s.RGBA(240, 244, 250, 0.95)),
		s.MaxLines(2),
		s.Grow(1),
	)
	hudPreviewStyle = s.Of(
		s.FontSize(13),
		s.LineHeight(1.35),
		s.TextColor(s.RGBA(236, 242, 252, 0.94)),
		s.MaxLines(2),
		s.Width(s.Fill),
	)
	hudSubmitBtnStyle = s.Of(
		s.Size(30, 30),
		s.Radius(15),
		s.NoShrink(true),
		s.Background(s.RGBA(48, 209, 88, 0.92)),
		s.TextColor(s.RGB(10, 24, 14)),
		s.Hover(s.Background(s.RGBA(64, 224, 104, 1.0))),
		s.Pressed(s.Background(s.RGBA(38, 182, 74, 1.0))),
	)
	hudCancelBtnStyle = s.Of(
		s.Size(30, 30),
		s.Radius(15),
		s.NoShrink(true),
		s.Background(s.RGBA(255, 255, 255, 0.10)),
		s.TextColor(s.RGBA(226, 232, 244, 0.85)),
		s.Hover(s.Background(s.RGBA(255, 255, 255, 0.18))),
		s.Pressed(s.Background(s.RGBA(255, 255, 255, 0.24))),
	)
	hudMiniCancelStyle = s.Of(
		s.Size(24, 24),
		s.Radius(12),
		s.NoShrink(true),
		s.Background(s.RGBA(255, 255, 255, 0.08)),
		s.TextColor(s.RGBA(215, 222, 236, 0.78)),
		s.Hover(s.Background(s.RGBA(255, 255, 255, 0.16))),
		s.Pressed(s.Background(s.RGBA(255, 255, 255, 0.22))),
	)
	waveBoxStyle = s.Of(
		s.Grow(1),
		s.Height(36),
	)
)

func (a *app) panelView() {
	// Esc cancels recording/transcription or dismisses the result toast.
	ui.Shortcut(0, ui.KeyEscape, func() {
		a.cancelDictation()
	})
	// Enter submits while recording.
	ui.Shortcut(0, ui.KeyEnter, func() {
		if a.mode.Peek() == modeRecording {
			a.submitDictation()
		}
	})

	var waveEl ui.Element

	ui.Column().Style(hudPillStyle).Children(func() {
		// 1. Recording state
		ui.Show(func() bool { return a.mode.Get() == modeRecording }, func() {
			ui.Effect(func() {
				_ = a.peakTick.Get()
				if waveEl.Valid() {
					waveEl.Repaint()
				}
			})

			ui.Show(func() bool { return a.liveText.Get() != "" }, func() {
				ui.Text(func() string {
					return tailRunes(a.liveText.Get(), 72)
				}).Style(hudPreviewStyle)
			})

			ui.Row().Style(hudRowStyle).Children(func() {
				// Recording indicator dot with subtle halo when speaking.
				ui.Box().Style(
					s.Size(18, 18),
					s.Radius(9),
					s.NoShrink(true),
					s.Align(s.Center),
					s.Justify(s.Center),
					s.Dynamic(func() s.Attr {
						if a.speaking.Get() {
							return s.Background(s.RGBA(255, 69, 58, 0.30))
						}
						return s.Background(s.RGBA(255, 69, 58, 0.14))
					}),
				).Children(func() {
					ui.Box().Style(
						s.Size(10, 10),
						s.Radius(5),
						s.Background(s.RGB(255, 69, 58)),
					)
				})

				// Fixed-width scrolling waveform visualizer.
				ui.Box().Style(waveBoxStyle).Ref(&waveEl).Draw(func(p *ui.Painter, bounds ui.Rect) {
					a.mu.Lock()
					peaks := a.peaks
					speaking := a.speaking.Peek()
					a.mu.Unlock()
					drawWaveform(p, bounds, peaks, speaking)
				})

				// Elapsed recording timer (tabular digits).
				ui.Text(func() string {
					sec := a.elapsedSec.Get()
					return fmt.Sprintf("%02d:%02d", sec/60, sec%60)
				}).Style(hudTimerStyle)

				// Submit & Cancel icon buttons.
				ui.Row().Style(s.Gap(6), s.Align(s.Center), s.NoShrink(true)).Children(func() {
					ui.ButtonBase().Key("panel-submit").Label("提交转写").Style(hudSubmitBtnStyle).OnClick(a.submitDictation).Children(func() {
						ui.Icon(svgCheck).Style(s.Size(15, 15))
					})
					ui.ButtonBase().Key("panel-cancel").Label("取消听写").Style(hudCancelBtnStyle).OnClick(a.cancelDictation).Children(func() {
						ui.Icon(svgClose).Style(s.Size(14, 14))
					})
				})
			})

			ui.Text(func() string {
				if a.holding.Get() {
					if a.usingFnGet() {
						return "松开 fn 转写 · Esc 取消"
					}
					return "松开快捷键转写 · Esc 取消"
				}
				label := a.shortcutLabelGet()
				if label == "" || a.talkMode.Get() == 1 || a.shortcutErr.Get() != "" {
					return "Enter 提交 · Esc 取消"
				}
				if a.usingFnGet() {
					return "双击 fn 或 Enter 提交 · Esc 取消"
				}
				return fmt.Sprintf("%s 或 Enter 提交 · Esc 取消", label)
			}).Style(hudHintStyle)
		})

		// 2. Transcribing / Refining state (compact pill, or expanded with live text preview)
		ui.Show(func() bool { return isProcessingMode(a.mode.Get()) }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(10)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(10)).Children(func() {
					ui.Spinner().Label("正在处理").Style(
						s.FontSize(15),
						s.Dynamic(func() s.Attr {
							if a.mode.Get() == modeRefining {
								return s.TextColor(s.RGBA(192, 132, 252, 0.95))
							}
							return s.TextColor(s.RGBA(125, 211, 252, 0.95))
						}),
					)
					ui.Text(func() string {
						verb := "转写中…"
						if a.mode.Get() == modeRefining {
							verb = "润色中…"
						}
						t := a.transcribeTenths.Get()
						if t <= 0 {
							return verb
						}
						return fmt.Sprintf("%s %.1fs", verb, float64(t)/10.0)
					}).Style(s.FontSize(14), s.FontFeatures("tnum"), s.TextColor(s.RGBA(235, 240, 248, 0.94)))
				})
				ui.ButtonBase().Key("panel-cancel-trans").Label("取消处理").Style(hudMiniCancelStyle).OnClick(a.cancelDictation).Children(func() {
					ui.Icon(svgClose).Style(s.Size(12, 12))
				})
			})
			ui.Show(func() bool { return a.liveText.Get() != "" }, func() {
				ui.Text(func() string {
					return tailRunes(a.liveText.Get(), 72)
				}).Style(hudPreviewStyle)
			})
		})

		ui.Show(func() bool { return a.mode.Get() == modeCopied }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(svgCheckCircle).Style(s.Size(18, 18), s.TextColor(s.RGB(52, 211, 108)))
				ui.Text("已复制，按 ⌘V 粘贴").Style(s.FontSize(13.5), s.TextColor(s.RGB(240, 244, 250)))
			})
		})
		ui.Show(func() bool { return a.mode.Get() == modeError }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
				ui.Icon(svgAlert).Style(s.Size(18, 18), s.NoShrink(true), s.TextColor(s.RGB(255, 105, 97)))
				ui.Text(a.statusMsg).Style(hudBodyStyle)
			})
		})
	})
}

func drawWaveform(p *ui.Painter, bounds ui.Rect, peaks []audio.Peak, speaking bool) {
	if bounds.W <= 0 || bounds.H <= 0 {
		return
	}
	midY := bounds.Y + bounds.H/2
	slotW := bounds.W / float32(waveBins)
	barW := max(float32(2), slotW-2)
	maxH := max(float32(4), bounds.H-4)

	// Right-align available peaks into the fixed waveBins slots so bars scroll
	// smoothly from right to left instead of stretching to full width at start.
	offset := waveBins - len(peaks)
	for i := 0; i < waveBins; i++ {
		x := bounds.X + float32(i)*slotW + (slotW-barW)/2
		pkIdx := i - offset
		if pkIdx < 0 || pkIdx >= len(peaks) {
			// Subtle idle baseline dot
			p.Fill(ui.Rect{X: x, Y: midY - 1.5, W: barW, H: 3}, s.RGBA(255, 255, 255, 0.16), barW/2)
			continue
		}
		pk := peaks[pkIdx]
		raw := max(pk.Max, -pk.Min)
		// Perceptual sqrt boost so normal speaking levels look lively.
		norm := float32(math.Sqrt(float64(min(float32(1), max(float32(0), raw*2.4)))))
		h := max(float32(3), norm*maxH)

		alpha := float32(0.42) + 0.56*norm
		col := s.RGBA(235, 242, 255, alpha)
		if speaking && norm > 0.28 {
			col = s.RGBA(125, 211, 252, alpha)
		}
		p.Fill(ui.Rect{X: x, Y: midY - h/2, W: barW, H: h}, col, barW/2)
	}
}

// runOnMain schedules fn on the UI/main thread safely via panel.Update.
func (a *app) runOnMain(fn func()) {
	if a.panel != nil {
		a.panel.Update(fn)
		return
	}
	fn()
}

// runOnMainSync runs fn on the UI/main thread and waits for it to finish.
// Never call from the main thread.
func (a *app) runOnMainSync(fn func()) {
	if a.panel == nil {
		fn()
		return
	}
	done := make(chan struct{})
	a.panel.Update(func() {
		defer close(done)
		fn()
	})
	// Bound the wait: if the main thread is stuck (modal permission
	// guide, quitting), proceed anyway instead of hanging the
	// recording goroutine forever. A late callback still runs fn,
	// which for the paste-time Hide is harmless.
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
}

// showPanelAt sizes and places the floating panel at the bottom center of
// the display under the cursor. Must be called on the main thread.
func (a *app) showPanelAt(w, h int, takeKey bool) {
	if a.panel == nil {
		return
	}
	a.panelW = w
	a.panelH = h
	a.panel.SetSize(w, h)
	d := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
	x := d.WorkArea.X + (d.WorkArea.Width-w)/2
	y := d.WorkArea.Y + d.WorkArea.Height - h - 40
	a.panel.SetPosition(x, y)
	if takeKey {
		a.panel.Show()
	} else {
		a.panel.ShowInactive()
	}
}

// resizePanelIfNeeded updates the floating panel geometry while keeping its
// bottom edge anchored, avoiding redundant window moves on repeated deltas.
func (a *app) resizePanelIfNeeded(w, h int) {
	if a.panel == nil || (a.panelW == w && a.panelH == h) {
		return
	}
	a.panelW = w
	a.panelH = h
	a.panel.SetSize(w, h)
	d := mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint())
	x := d.WorkArea.X + (d.WorkArea.Width-w)/2
	y := d.WorkArea.Y + d.WorkArea.Height - h - 40
	a.panel.SetPosition(x, y)
}

func (a *app) setLivePreview(gen int, text string) {
	a.runOnMain(func() {
		if a.isStale(gen) {
			return
		}
		a.liveText.Set(text)
		switch a.mode.Peek() {
		case modeRecording:
			if text == "" {
				a.resizePanelIfNeeded(panelRecW, panelRecH)
			} else {
				a.resizePanelIfNeeded(panelRecW, panelRecStreamH)
			}
		case modeTranscribing, modeRefining:
			if text == "" {
				a.resizePanelIfNeeded(panelTransW, panelTransH)
			} else {
				a.resizePanelIfNeeded(panelStreamProcW, panelStreamProcH)
			}
		}
	})
}

func (a *app) pressShortcut() {
	if a.shortcutDown {
		return
	}
	a.shortcutDown = a.releaseAvailable
	if a.talkMode.Peek() == 1 && a.mode.Peek() != modeRecording {
		if !isProcessingMode(a.mode.Peek()) {
			a.startDictation(true)
		}
		return
	}
	a.toggleDictation()
}

func (a *app) releaseShortcut() {
	a.shortcutDown = false
	if a.holding.Peek() && a.mode.Peek() == modeRecording {
		a.submitDictation()
	}
	a.holding.Set(false)
}

func (a *app) armFnHold() {
	if a.panel != nil && !permissionflow.Allowed(permissionflow.Microphone) {
		return
	}
	a.mu.Lock()
	if a.busy || a.micTestRec != nil {
		a.mu.Unlock()
		return
	}
	old := a.preBuf
	a.preBuf = startFnPreBuffer(a.set.DeviceID)
	a.mu.Unlock()
	if old != nil {
		old.Discard()
	}
}

func (a *app) disarmFnHold() {
	a.mu.Lock()
	old := a.preBuf
	a.preBuf = nil
	a.mu.Unlock()
	if old != nil {
		old.Discard()
	}
}

func (a *app) pressFnHold() {
	if a.mode.Peek() == modeRecording || isProcessingMode(a.mode.Peek()) {
		a.disarmFnHold()
		return
	}
	a.shortcutDown = true
	a.startDictation(true)
}

func (a *app) releaseFnHold() {
	a.releaseShortcut()
}

func (a *app) toggleDictation() {
	switch a.mode.Peek() {
	case modeRecording:
		a.submitDictation()
	case modeTranscribing, modeRefining:
		// Ignore toggle while transcription or refinement is in flight (Esc / ✕ cancels).
	default:
		a.startDictation(false)
	}
}

func (a *app) startDictation(hold bool) {
	if a.panel != nil && !permissionflow.Allowed(permissionflow.Microphone) {
		a.page.Set(0)
		a.showSettings()
		return
	}
	// Stop settings mic level preview if running so we don't contend for the device.
	a.stopMicTest()

	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return
	}
	preBuf := a.preBuf
	a.preBuf = nil
	ctx, cancel := context.WithCancel(context.Background())
	a.busy = true
	a.cancelled = false
	a.pendingStop = false
	a.cancelFn = cancel
	a.gen++
	gen := a.gen
	a.peaks = nil
	set := a.set
	a.mu.Unlock()

	if !hold && preBuf != nil {
		preBuf.Discard()
		preBuf = nil
	}

	a.holding.Set(hold)
	if hold {
		set.SilenceAutoStop = false
	}
	a.mode.Set(modeRecording)
	a.elapsedSec.Set(0)
	a.transcribeTenths.Set(0)
	a.speaking.Set(false)
	a.liveText.Set("")
	a.statusMsg.Set("")

	a.showPanelAt(panelRecW, panelRecH, true)
	a.updateTrayState(modeRecording)

	go a.recordLoop(ctx, gen, set, hold, preBuf)
}

func (a *app) submitDictation() {
	a.mu.Lock()
	rec := a.rec
	if a.busy && rec == nil {
		// User pressed submit before audiocapture.Open finished.
		a.pendingStop = true
	}
	a.mu.Unlock()
	if rec != nil {
		rec.RequestStop()
	}
}

func (a *app) cancelDictation() {
	a.holding.Set(false)
	a.mu.Lock()
	wasBusy := a.busy
	if wasBusy {
		a.cancelled = true
		a.gen++ // invalidate any in-flight work immediately
	}
	rec := a.rec
	preBuf := a.preBuf
	a.preBuf = nil
	cancel := a.cancelFn
	a.mu.Unlock()

	if preBuf != nil {
		preBuf.Discard()
	}
	if rec != nil {
		rec.RequestStop()
	}
	if cancel != nil {
		cancel()
	}
	a.liveText.Set("")
	a.mode.Set(modeIdle)
	a.updateTrayState(modeIdle)
	if a.panel != nil {
		a.panel.Hide()
	}
}

func (a *app) isStale(gen int) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return gen != a.gen || a.cancelled
}

func (a *app) scheduleHide(gen int, after time.Duration) {
	time.AfterFunc(after, func() {
		a.runOnMain(func() {
			if a.isStale(gen) {
				return
			}
			m := a.mode.Peek()
			if m == modeRecording || isProcessingMode(m) {
				return
			}
			a.mode.Set(modeIdle)
			if a.panel != nil {
				a.panel.Hide()
			}
		})
	})
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

type preAudioFrame struct {
	samples  []float32
	speaking bool
}

// fnPreBuffer captures audio silently from fn key-down during fnHoldDelay so
// intentional push-to-talk holds never lose the opening syllable while quick
// IME-switching taps discard the buffer with no UI flash.
type fnPreBuffer struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu           sync.Mutex
	rec          *audiocapture.Recorder
	frames       []preAudioFrame
	totalSamples int
	handedOff    bool
	err          error
}

func startFnPreBuffer(deviceID string) *fnPreBuffer {
	ctx, cancel := context.WithCancel(context.Background())
	pb := &fnPreBuffer{
		cancel: cancel,
		done:   make(chan struct{}),
	}
	go pb.run(ctx, deviceID)
	return pb
}

func (pb *fnPreBuffer) run(ctx context.Context, deviceID string) {
	defer close(pb.done)

	rec, err := audiocapture.Open(audiocapture.Options{
		DeviceID:     deviceID,
		Format:       audiocapture.PresetSpeech,
		HighPass:     true,
		WaveformBins: waveBins,
		VAD: &audiocapture.VADOptions{
			ThresholdDB:        -38,
			AdaptiveNoiseFloor: true,
			MinSilence:         streamVADMinSilence,
		},
	})
	if err != nil {
		pb.mu.Lock()
		pb.err = err
		pb.mu.Unlock()
		return
	}
	if err := rec.Start(); err != nil {
		_ = rec.Close()
		pb.mu.Lock()
		pb.err = err
		pb.mu.Unlock()
		return
	}

	pb.mu.Lock()
	pb.rec = rec
	pb.mu.Unlock()

	const maxPreSamples = 2 * 16000
	buf := make([]float32, 1024)
	for {
		n, rerr := rec.ReadFloat32(ctx, buf)
		if n > 0 {
			cp := make([]float32, n)
			copy(cp, buf[:n])
			spk := rec.Speaking()
			pb.mu.Lock()
			if pb.totalSamples+n <= maxPreSamples {
				pb.frames = append(pb.frames, preAudioFrame{samples: cp, speaking: spk})
				pb.totalSamples += n
			}
			pb.mu.Unlock()
		}
		if rerr != nil {
			break
		}
	}

	pb.mu.Lock()
	if !pb.handedOff && pb.rec != nil {
		_ = pb.rec.Close()
		pb.rec = nil
	}
	pb.mu.Unlock()
}

func (pb *fnPreBuffer) Discard() {
	pb.cancel()
}

func (pb *fnPreBuffer) Take(ctx context.Context) (*audiocapture.Recorder, []preAudioFrame) {
	pb.mu.Lock()
	pb.handedOff = true
	pb.mu.Unlock()
	pb.cancel()

	select {
	case <-pb.done:
	case <-ctx.Done():
		pb.mu.Lock()
		pb.handedOff = false
		if pb.rec != nil {
			_ = pb.rec.Close()
			pb.rec = nil
		}
		pb.mu.Unlock()
		return nil, nil
	}

	pb.mu.Lock()
	defer pb.mu.Unlock()
	if pb.err != nil || pb.rec == nil {
		return nil, nil
	}
	rec := pb.rec
	frames := pb.frames
	pb.rec = nil
	pb.frames = nil
	return rec, frames
}

func shouldSilentlyDismissShortHold(hold bool, dur time.Duration) bool {
	return hold && dur < minRecordingDur
}

func (a *app) recordLoop(ctx context.Context, gen int, set appSettings, hold bool, preBuf *fnPreBuffer) {
	defer func() {
		a.mu.Lock()
		if a.gen == gen {
			a.cancelFn = nil
		}
		a.busy = false
		a.rec = nil
		a.pendingStop = false
		a.mu.Unlock()
	}()

	var (
		tmp       recordingFile
		ww        *audiocapture.WAVWriter
		streamer  *liveDictation
		fullAudio []float32
	)
	if set.StreamMode {
		streamer = startLiveDictation(ctx, set.Language, audiocapture.PresetSpeech.SampleRate, func(text string) {
			a.setLivePreview(gen, text)
		})
		defer streamer.Close()
	} else {
		var err error
		tmp, err = newRecording()
		if err != nil {
			if preBuf != nil {
				preBuf.Discard()
			}
			a.finishError(gen, err)
			return
		}
		defer tmp.cleanup()
		ww, err = audiocapture.NewWAVWriter(tmp, audiocapture.PresetSpeech, audiocapture.WAVPCM16)
		if err != nil {
			if preBuf != nil {
				preBuf.Discard()
			}
			a.finishError(gen, err)
			return
		}
	}

	var (
		rec       *audiocapture.Recorder
		preFrames []preAudioFrame
		err       error
	)
	if preBuf != nil {
		rec, preFrames = preBuf.Take(ctx)
	}
	if rec == nil {
		if a.isStale(gen) || ctx.Err() != nil {
			if ww != nil {
				_ = ww.Close()
			}
			a.resetIdleIfCurrent(gen)
			return
		}
		vad := &audiocapture.VADOptions{
			ThresholdDB:        -38,
			AdaptiveNoiseFloor: true,
			MinSilence:         streamVADMinSilence,
		}
		if set.SilenceAutoStop {
			vad.SilenceTimeout = 1200 * time.Millisecond
			vad.RequireSpeechForTimeout = true
		}

		rec, err = audiocapture.Open(audiocapture.Options{
			DeviceID:     set.DeviceID,
			Format:       audiocapture.PresetSpeech,
			HighPass:     true,
			WaveformBins: waveBins,
			VAD:          vad,
		})
		if err != nil {
			if ww != nil {
				_ = ww.Close()
			}
			a.finishError(gen, fmt.Errorf("无法打开麦克风，请在设置中重新选择"))
			return
		}

		if err := rec.Start(); err != nil {
			_ = rec.Close()
			if ww != nil {
				_ = ww.Close()
			}
			a.finishError(gen, fmt.Errorf("无法录音，请检查麦克风连接和权限"))
			return
		}
	}

	a.mu.Lock()
	a.rec = rec
	shouldStop := a.cancelled || a.pendingStop || ctx.Err() != nil
	a.mu.Unlock()
	if shouldStop {
		rec.RequestStop()
	}

	var writeErr error
	for _, pf := range preFrames {
		if len(pf.samples) == 0 {
			continue
		}
		if set.StreamMode {
			fullAudio = append(fullAudio, pf.samples...)
			streamer.Append(pf.samples)
		} else if werr := ww.WriteFloat32(pf.samples); werr != nil {
			writeErr = werr
			rec.RequestStop()
			break
		}
	}

	buf := make([]float32, 1024)
	var scratch []audio.Peak
	lastUI := time.Now()

	for writeErr == nil {
		n, rerr := rec.ReadFloat32(ctx, buf)
		if n > 0 {
			spk := rec.Speaking()
			if set.StreamMode {
				fullAudio = append(fullAudio, buf[:n]...)
				streamer.Append(buf[:n])
			} else if werr := ww.WriteFloat32(buf[:n]); werr != nil {
				writeErr = werr
				rec.RequestStop()
				break
			}
			if time.Since(lastUI) >= 50*time.Millisecond {
				lastUI = time.Now()
				peaks := append([]audio.Peak(nil), rec.Peaks(scratch)...)
				sec := int(rec.Duration().Seconds())
				a.mu.Lock()
				if gen == a.gen {
					a.peaks = peaks
				}
				a.mu.Unlock()
				a.runOnMain(func() {
					if a.isStale(gen) || a.mode.Peek() != modeRecording {
						return
					}
					a.elapsedSec.Set(sec)
					a.speaking.Set(spk)
					a.peakTick.Update(func(v int) int { return v + 1 })
				})
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) && !errors.Is(rerr, context.Canceled) {
				_ = rec.Close()
				if ww != nil {
					_ = ww.Close()
				}
				a.finishError(gen, rerr)
				return
			}
			break
		}
	}

	var dur time.Duration
	if set.StreamMode {
		dur = time.Duration(len(fullAudio)) * time.Second / time.Duration(audiocapture.PresetSpeech.SampleRate)
	} else {
		dur = ww.Duration()
	}
	if dur <= 0 {
		dur = rec.Duration()
	}
	_ = rec.Close()
	var wwErr error
	if ww != nil {
		wwErr = ww.Close()
	}

	if a.isStale(gen) || ctx.Err() != nil {
		a.resetIdleIfCurrent(gen)
		return
	}
	if writeErr != nil {
		a.finishError(gen, fmt.Errorf("写入录音失败：%w", writeErr))
		return
	}
	if wwErr != nil {
		a.finishError(gen, fmt.Errorf("生成 WAV 失败：%w", wwErr))
		return
	}
	if shouldSilentlyDismissShortHold(hold, dur) {
		a.resetIdleIfCurrent(gen)
		return
	}
	if dur < minRecordingDur {
		a.finishError(gen, fmt.Errorf("录音太短，请再说一次"))
		return
	}

	// Switch panel to Transcribing pill without stealing focus again.
	a.runOnMain(func() {
		if a.isStale(gen) {
			return
		}
		a.mode.Set(modeTranscribing)
		a.transcribeTenths.Set(0)
		if a.liveText.Peek() != "" {
			a.resizePanelIfNeeded(panelStreamProcW, panelStreamProcH)
		} else {
			a.resizePanelIfNeeded(panelTransW, panelTransH)
		}
		a.updateTrayState(modeTranscribing)
	})

	// Live processing elapsed timer (0.1s resolution across transcribing & refining).
	transStart := time.Now()
	stopTimer := make(chan struct{})
	var stopOnce sync.Once
	stopProgress := func() {
		stopOnce.Do(func() { close(stopTimer) })
	}
	defer stopProgress()
	go func() {
		tk := time.NewTicker(100 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopTimer:
				return
			case <-ctx.Done():
				return
			case <-tk.C:
				tenths := int(time.Since(transStart) / (100 * time.Millisecond))
				a.runOnMain(func() {
					if !a.isStale(gen) && isProcessingMode(a.mode.Peek()) {
						a.transcribeTenths.Set(tenths)
					}
				})
			}
		}
	}()

	var text string
	if set.StreamMode {
		text, err = streamer.Finish()
		fallback := false
		if err == nil && strings.TrimSpace(text) == "" {
			// The server VAD can miss quiet speech that local capture
			// detected; retry once with the full-recording upload.
			fallback = len(fullAudio) > 0
			if fallback {
				log.Println("live dictation returned empty transcript, falling back to full upload")
			}
		} else if err != nil && shouldFallbackAfterLiveError(err) {
			fallback = len(fullAudio) > 0
			if fallback {
				log.Println("live dictation failed, falling back to full upload:", err)
			}
		}
		if fallback && !a.isStale(gen) && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
			fullWAV := encodeWAVPCM16(fullAudio, audiocapture.PresetSpeech.SampleRate)
			text, err = transcribeWAV(ctx, fullWAV, set.Language, dur, streamer.SessionID())
			if err == nil {
				if trimmed := strings.TrimSpace(text); trimmed != "" {
					a.setLivePreview(gen, trimmed)
				}
			}
		}
	} else {
		text, err = transcribe(ctx, tmp.File, set.Language, dur)
	}

	if a.isStale(gen) || errors.Is(err, context.Canceled) {
		stopProgress()
		a.resetIdleIfCurrent(gen)
		return
	}
	if err != nil {
		stopProgress()
		a.finishError(gen, err)
		return
	}

	text = strings.TrimSpace(text)
	if text == "" {
		stopProgress()
		a.finishError(gen, fmt.Errorf("没有识别到语音"))
		return
	}

	if set.RefineOutput {
		a.runOnMain(func() {
			if a.isStale(gen) {
				return
			}
			a.mode.Set(modeRefining)
			if set.StreamMode {
				a.liveText.Set(text)
				a.resizePanelIfNeeded(panelStreamProcW, panelStreamProcH)
			}
			a.updateTrayState(modeRefining)
		})
		var onPartial func(string)
		if set.StreamMode {
			onPartial = func(partial string) {
				if trimmed := strings.TrimSpace(partial); trimmed != "" {
					a.setLivePreview(gen, trimmed)
				}
			}
		}
		refined, rerr := a.refineWithRetryStream(ctx, text, set.Language, set.RefineModel, set.RefineGlossary, onPartial)
		if a.isStale(gen) || errors.Is(rerr, context.Canceled) {
			stopProgress()
			a.resetIdleIfCurrent(gen)
			return
		}
		if rerr != nil {
			log.Println("refine fallback:", rerr)
		} else {
			refined = strings.TrimSpace(refined)
			if refined == "" {
				stopProgress()
				a.finishError(gen, fmt.Errorf("没有识别到有效语音"))
				return
			}
			text = refined
		}
	}
	stopProgress()

	a.recordHistory(text)

	insert := formatInsertText(text, set.TrailingSpace)
	pasted := false
	if set.AutoPaste {
		// Hide the panel first so macOS returns keyboard focus to the target app
		// before sending ⌘V.
		a.runOnMainSync(func() {
			if a.panel != nil {
				a.panel.Hide()
			}
		})
		time.Sleep(60 * time.Millisecond)
		if a.isStale(gen) {
			return
		}
		pasted = pasteText(insert, set.RestoreClipboard)
	} else {
		mygo.Clipboard.WriteText(insert)
	}

	a.finishDelivery(gen, pasted)
}

func (a *app) finishDelivery(gen int, pasted bool) {
	if pasted {
		a.resetIdleIfCurrent(gen)
		return
	}
	a.runOnMain(func() {
		if a.isStale(gen) {
			return
		}
		a.mode.Set(modeCopied)
		a.showPanelAt(panelCopyW, panelCopyH, false)
		a.updateTrayState(modeIdle)
		a.scheduleHide(gen, 2200*time.Millisecond)
	})
}

func (a *app) resetIdleIfCurrent(gen int) {
	a.runOnMain(func() {
		a.mu.Lock()
		same := gen == a.gen
		a.mu.Unlock()
		if !same {
			return
		}
		a.liveText.Set("")
		a.mode.Set(modeIdle)
		a.updateTrayState(modeIdle)
		if a.panel != nil {
			a.panel.Hide()
		}
	})
}

func (a *app) finishError(gen int, err error) {
	a.runOnMain(func() {
		if a.isStale(gen) {
			return
		}
		a.mode.Set(modeError)
		a.statusMsg.Set(truncateRunes(err.Error(), 96))
		a.showPanelAt(panelResultW, panelResultH, false)
		a.updateTrayState(modeIdle)
	})
	a.scheduleHide(gen, 3000*time.Millisecond)
}

func formatInsertText(text string, trailingSpace bool) string {
	if !trailingSpace || text == "" {
		return text
	}
	if strings.HasSuffix(text, " ") || strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\t") {
		return text
	}
	return text + " "
}

type recordingFile struct{ *os.File }

func newRecording() (recordingFile, error) {
	f, err := os.CreateTemp("", "gptvoice-*.wav")
	return recordingFile{f}, err
}
func (f recordingFile) cleanup() {
	_ = f.Close()
	_ = os.Remove(f.Name())
}
