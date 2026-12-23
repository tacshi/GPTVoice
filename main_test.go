package main

import (
	"context"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"
)

func TestPanelViewAllModes(t *testing.T) {
	a := newApp()
	tt := ui.NewTester(a.panelView, panelRecW, panelRecH)

	// Recording mode
	a.mode.Set(modeRecording)
	a.elapsedSec.Set(7)
	a.speaking.Set(true)
	a.peakTick.Set(1)
	tt.Frame()
	joined := strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "00:07") {
		t.Errorf("recording mode missing timer 00:07 in %q", joined)
	}

	// Recording mode with live streaming preview
	a.streamPending.Set(1)
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "后台转写中") {
		t.Errorf("recording mode missing background stream indicator")
	}
	a.liveText.Set("帮我把流式转写加上实时预览")
	a.streamPending.Set(0)
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "帮我把流式转写加上实时预览") {
		t.Errorf("recording mode missing liveText preview")
	}

	// Transcribing mode (with streamed preview)
	a.mode.Set(modeTranscribing)
	a.transcribeTenths.Set(12)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "转写中") || !strings.Contains(joined, "1.2s") || !strings.Contains(joined, "帮我把流式转写加上实时预览") {
		t.Errorf("transcribing mode missing 转写中/1.2s/preview in %q", joined)
	}

	// Refining mode (with streaming refined text)
	a.mode.Set(modeRefining)
	a.transcribeTenths.Set(18)
	a.liveText.Set("帮我为流式转写加上实时预览。")
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "润色中") || !strings.Contains(joined, "1.8s") || !strings.Contains(joined, "帮我为流式转写加上实时预览。") {
		t.Errorf("refining mode missing 润色中/1.8s/preview in %q", joined)
	}

	a.finishDelivery(a.gen, true)
	tt.Frame()
	if a.mode.Peek() != modeIdle || len(tt.Texts()) != 0 {
		t.Fatalf("paste left visible feedback: %v", tt.Texts())
	}

	a.mode.Set(modeTranscribing)
	a.finishDelivery(a.gen, false)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "按 ⌘V 粘贴") {
		t.Errorf("paste-failed mode missing 按 ⌘V 粘贴 hint in %q", joined)
	}

	// Error mode
	a.mode.Set(modeError)
	a.statusMsg.Set("登录已过期（401），请打开 ChatGPT/Codex 重新登录")
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "401") {
		t.Errorf("error mode missing 401 message in %q", joined)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("panelView untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("panelView static effects: %v", se)
	}
}

func TestPanelEscCancelsRecording(t *testing.T) {
	a := newApp()
	tt := ui.NewTester(a.panelView, panelRecW, panelRecH)

	ctx, cancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.busy = true
	a.gen = 1
	a.cancelFn = cancel
	a.mu.Unlock()
	a.mode.Set(modeRecording)
	tt.Frame()

	tt.Key(0, ui.KeyEscape)
	tt.Frame()

	if a.mode.Peek() != modeIdle {
		t.Errorf("Esc did not cancel recording: mode = %v, want idle", a.mode.Peek())
	}
	if ctx.Err() == nil {
		t.Errorf("Esc did not cancel in-flight context")
	}
	if !a.isStale(1) {
		t.Errorf("Esc did not invalidate generation 1")
	}
}

func TestSettingsViewConstructsAndReacts(t *testing.T) {
	a := newApp()
	a.devices.Set([]audiocapture.Device{
		{ID: "mic-1", Name: "MacBook Pro 麦克风", Kind: audiocapture.KindMicrophone, IsDefault: true},
		{ID: "mic-2", Name: "AirPods Pro", Kind: audiocapture.KindMicrophone},
	})
	a.mu.Lock()
	a.permStatus[permissionflow.Microphone] = permState{Status: permissionflow.Granted}
	a.permStatus[permissionflow.Accessibility] = permState{Status: permissionflow.Denied}
	a.mu.Unlock()
	a.historySig.Set([]historyEntry{
		{ID: 1, Text: "GPT 的语音转文字识别真准，我已经能直接粘贴进来用了。", At: time.Now().Unix()},
		{ID: 2, Text: "Second history item for verification.", At: time.Now().Add(-24 * time.Hour).Unix()},
	})

	a.releaseAvailable = true
	a.swAutoPaste.Set(true)
	a.swRefine.Set(true)
	a.models.Set([]codexModel{
		{Slug: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
		{Slug: "gpt-6-luna", DisplayName: "GPT-6-Luna"},
	})
	tt := ui.NewTester(a.settingsView, 540, 820)
	joined := strings.Join(tt.Texts(), " ")
	for _, want := range []string{"快捷键", "按住说话", "文字输入", "流式模式", "边说边转写与实时预览", "智能润色", "轻量模型优化输出", "润色模型", "如何允许自动粘贴", "最近转写"} {
		if !strings.Contains(joined, want) {
			t.Errorf("settings missing %q in %q", want, joined)
		}
	}

	if err := tt.Click("如何允许自动粘贴"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	pane, _ := controlGuide(systemVersion())
	if !strings.Contains(strings.Join(tt.Texts(), " "), pane) {
		t.Fatal(tt.Texts())
	}
	a.talkMode.Set(1)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "松开转写") || strings.Contains(joined, "停顿") {
		t.Fatal(joined)
	}
	a.page.Set(1)
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "麦克风已允许") {
		t.Fatal(tt.Texts())
	}
	a.page.Set(2)
	tt.Frame()
	if !strings.Contains(strings.Join(tt.Texts(), " "), "Second history") {
		t.Fatal(tt.Texts())
	}

	if strings.Contains(joined, "输入监控") {
		t.Errorf("settings should not show unused v2 InputMonitoring permission")
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("settingsView untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("settingsView static effects: %v", se)
	}
}

func TestCancelIdleIsSafe(t *testing.T) {
	a := newApp()
	a.cancelDictation()
	if a.mode.Peek() != modeIdle {
		t.Errorf("mode = %v, want idle", a.mode.Peek())
	}
}

func TestFormatInsertText(t *testing.T) {
	cases := []struct {
		text     string
		trailing bool
		want     string
	}{
		{"hello", true, "hello "},
		{"hello ", true, "hello "},
		{"hello\n", true, "hello\n"},
		{"hello", false, "hello"},
		{"", true, ""},
	}
	for _, tc := range cases {
		if got := formatInsertText(tc.text, tc.trailing); got != tc.want {
			t.Errorf("formatInsertText(%q, %v) = %q, want %q", tc.text, tc.trailing, got, tc.want)
		}
	}
}

func TestFormatHTTPError(t *testing.T) {
	err401 := formatHTTPError(http.StatusUnauthorized, []byte(`{"detail":"token expired"}`))
	if !strings.Contains(err401.Error(), "401") || !strings.Contains(err401.Error(), "重新登录") {
		t.Errorf("unexpected 401 error: %v", err401)
	}
	err403HTML := formatHTTPError(http.StatusForbidden, []byte(`<!DOCTYPE html><html>Cloudflare</html>`))
	if strings.Contains(err403HTML.Error(), "<html>") {
		t.Errorf("403 HTML should not leak raw markup: %v", err403HTML)
	}
	err500JSON := formatHTTPError(http.StatusInternalServerError, []byte(`{"error":{"message":"upstream down"}}`))
	if !strings.Contains(err500JSON.Error(), "upstream down") {
		t.Errorf("500 JSON error missing message: %v", err500JSON)
	}
}

func TestParseScutilProxy(t *testing.T) {
	sample := `<dictionary> {
  ExceptionsList : <array> {
    0 : localhost
    1 : *.local
  }
  ExcludeSimpleHostnames : 1
  HTTPEnable : 1
  HTTPPort : 1081
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 1081
  HTTPSProxy : 127.0.0.1
  SOCKSEnable : 0
}`
	cfg := parseScutilProxy(sample)
	u1, _ := url.Parse("https://chatgpt.com/backend-api/transcribe")
	p1, err := cfg.proxyForURL(u1)
	if err != nil || p1 == nil || p1.String() != "http://127.0.0.1:1081" {
		t.Errorf("chatgpt proxy = %v, %v; want http://127.0.0.1:1081", p1, err)
	}
	u2, _ := url.Parse("https://foo.local/bar")
	p2, err := cfg.proxyForURL(u2)
	if err != nil || p2 != nil {
		t.Errorf("*.local proxy = %v, %v; want nil", p2, err)
	}
	u3, _ := url.Parse("http://localhost:8080")
	p3, err := cfg.proxyForURL(u3)
	if err != nil || p3 != nil {
		t.Errorf("localhost proxy = %v, %v; want nil", p3, err)
	}
}

// TestRenderVisualSnapshots writes PNG renders to an existing GPTVOICE_RENDER_DIR,
// allowing visual inspection of all UI states.
func TestRenderVisualSnapshots(t *testing.T) {
	outDir := os.Getenv("GPTVOICE_RENDER_DIR")
	if outDir == "" {
		t.Skip("set GPTVOICE_RENDER_DIR to generate visual snapshots")
	}
	root, err := os.OpenRoot(outDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	save := func(name string, view func(), w, h int) {
		img := ui.Render(view, w, h, 2)
		f, err := root.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if err := png.Encode(f, img); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Panel: Recording (compact & with live stream preview)
	a := newApp()
	a.mode.Set(modeRecording)
	a.elapsedSec.Set(14)
	a.speaking.Set(true)
	peaks := make([]audio.Peak, 36)
	for i := range peaks {
		v := float32(0.06 + 0.34*math.Abs(math.Sin(float64(i)*0.45))*math.Abs(math.Cos(float64(i)*0.17)))
		peaks[i] = audio.Peak{Min: -v, Max: v}
	}
	a.peaks = peaks
	a.holding.Set(true)
	save("panel_recording.png", a.panelView, panelRecW, panelRecH)

	a.liveText.Set("我们已经支持了流式转写模式，说话停顿时会在后台分段识别并实时预览。")
	save("panel_recording_stream.png", a.panelView, panelRecW, panelRecStreamH)

	// 2. Panel: Transcribing & Refining (compact & with stream preview)
	a.liveText.Set("")
	a.mode.Set(modeTranscribing)
	a.transcribeTenths.Set(14)
	save("panel_transcribing.png", a.panelView, panelTransW, panelTransH)

	a.mode.Set(modeRefining)
	a.transcribeTenths.Set(21)
	save("panel_refining.png", a.panelView, panelTransW, panelTransH)

	a.liveText.Set("我们已经支持流式转写模式，说话停顿时会自动分段识别并实时预览。")
	save("panel_refining_stream.png", a.panelView, panelStreamProcW, panelStreamProcH)
	a.liveText.Set("")

	a.mode.Set(modeCopied)
	save("panel_fallback.png", a.panelView, panelCopyW, panelCopyH)

	// 5. Panel: Error
	a.mode.Set(modeError)
	a.statusMsg.Set("登录已过期（401），请打开 ChatGPT/Codex 重新登录")
	save("panel_error.png", a.panelView, panelResultW, panelResultH)

	// 6. Settings window
	a2 := newApp()
	a2.devices.Set([]audiocapture.Device{
		{ID: "mic-1", Name: "MacBook Pro 麦克风", Kind: audiocapture.KindMicrophone, IsDefault: true},
		{ID: "mic-2", Name: "AirPods Pro", Kind: audiocapture.KindMicrophone},
	})
	a2.micLevel.Set(0.62)
	a2.testText.Set("可以连接到 ChatGPT")
	a2.testOK.Set(true)
	a2.mu.Lock()
	a2.permStatus[permissionflow.Microphone] = permState{Status: permissionflow.Granted}
	a2.permStatus[permissionflow.Accessibility] = permState{Status: permissionflow.Denied}
	a2.mu.Unlock()
	a2.historySig.Set([]historyEntry{
		{ID: 1, Text: "GPT 的语音转文字识别真准，我已经能直接粘贴进来用了。", At: time.Now().Unix()},
		{ID: 2, Text: "帮我检查一下这段 Go 代码里的竞态条件和内存泄漏问题。", At: time.Now().Add(-20 * time.Minute).Unix()},
	})
	a2.releaseAvailable = true
	a2.fnAvailable = true
	a2.swAutoPaste.Set(true)
	a2.swRefine.Set(true)
	a2.models.Set([]codexModel{
		{Slug: "gpt-6.3-astra", DisplayName: "GPT-6.3-Astra"},
		{Slug: "gpt-6.2-sol", DisplayName: "GPT-6.2-Sol"},
		{Slug: "gpt-6-luna", DisplayName: "GPT-6-Luna"},
	})
	a2.talkMode.Set(1)
	for page, name := range []string{"settings", "audio", "history"} {
		a2.page.Set(page)
		h := 620
		if page == 0 {
			h = 840
		}
		save(name+".png", a2.settingsView, 560, h)
	}
	a2.page.Set(0)
	a2.swFnKey.Set(true)
	save("settings_fn.png", a2.settingsView, 520, 620)
}

func TestMigrateLegacyHistory(t *testing.T) {
	out := migrateLegacyHistory([]string{"第一条", "", "第二条"})
	if len(out) != 2 || out[0].Text != "第一条" || out[1].Text != "第二条" {
		t.Fatalf("migrated = %+v", out)
	}
	if out[0].ID <= out[1].ID {
		t.Errorf("IDs must preserve legacy order (newest first): %d <= %d", out[0].ID, out[1].ID)
	}
	if got := migrateLegacyHistory(nil); len(got) != 0 {
		t.Errorf("empty legacy migrated to %d entries", len(got))
	}
}

func TestProxyExceptions(t *testing.T) {
	cfg := systemProxyConfig{
		httpsProxy: "http://127.0.0.1:1081",
		exceptions: []string{"<local>", "*.corp.example", "10.0.0.0/8", "intranet.example.com"},
	}
	bypass := []string{
		"https://localhost/",               // <local>: no dot
		"https://printer.local/",           // <local>: .local suffix
		"https://10.1.2.3/",                // CIDR exception
		"https://a.corp.example/",          // wildcard exception
		"https://db.intranet.example.com/", // bare domain matches subdomains
	}
	for _, raw := range bypass {
		u, _ := url.Parse(raw)
		got, err := cfg.proxyForURL(u)
		if err != nil || got != nil {
			t.Errorf("%s: got proxy %v err %v, want bypass", raw, got, err)
		}
	}
	proxied := []string{
		"https://chatgpt.com/backend-api/transcribe",
		"https://11.0.0.1/",
		"https://notintranet.example.com/",
		"https://corp.example.evil.com/",
	}
	for _, raw := range proxied {
		u, _ := url.Parse(raw)
		got, err := cfg.proxyForURL(u)
		if err != nil || got == nil {
			t.Errorf("%s: got proxy %v err %v, want proxied", raw, got, err)
		}
	}
}

func TestHoldReleaseDuringStartup(t *testing.T) {
	a := newApp()
	a.releaseAvailable = true
	a.talkMode.Set(1)
	a.mode.Set(modeRecording)
	a.busy = true
	a.holding.Set(true)
	a.shortcutDown = true
	a.pressShortcut()
	if a.pendingStop {
		t.Fatal("repeat submitted recording")
	}
	a.releaseShortcut()
	if !a.pendingStop || a.holding.Peek() || a.shortcutDown {
		t.Fatal("release lost before recorder opened")
	}
	a.pendingStop = false
	a.releaseShortcut()
	if a.pendingStop {
		t.Fatal("release submitted unrelated recording")
	}
	a.holding.Set(true)
	a.cancelDictation()
	a.releaseShortcut()
	if a.pendingStop {
		t.Fatal("release submitted cancelled recording")
	}
}

func TestControlGuide(t *testing.T) {
	for version, want := range map[string]string{"26.6": "辅助功能", "27.2": "Device Control and Data Access", "27.3.1": "System & App Protection Override", "28.0": "System & App Protection Override"} {
		pane, steps := controlGuide(version)
		if pane != want || len(steps) == 0 {
			t.Errorf("%s: %s %v", version, pane, steps)
		}
	}
}

type mockUpload func(*http.Request) (*http.Response, error)

func (fn mockUpload) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func TestSilentRecordingUpload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, ".codex"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".codex", "auth.json"), []byte(`{"tokens":{"access_token":"test"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	old := transcribeClient
	defer func() { transcribeClient = old }()
	transcribeClient = &http.Client{Transport: mockUpload(func(req *http.Request) (*http.Response, error) {
		f, _, err := req.FormFile("file")
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		b, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		if len(b) < 32044 || string(b[:4]) != "RIFF" || req.FormValue("duration_ms") != "1000" {
			t.Errorf("incorrect upload, %d bytes", len(b))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"text":""}`))}, nil
	})}
	if _, err := testTranscribe(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFnKeyTrackerToggle(t *testing.T) {
	toggles := 0
	holdStarts := 0
	holdEnds := 0
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tr := newFnKeyTracker(fnKeyCallbacks{
		isPTT:       func() bool { return false },
		isRecording: func() bool { return false },
		onToggle:    func() { toggles++ },
		onHoldStart: func() { holdStarts++ },
		onHoldEnd:   func() { holdEnds++ },
		nowFunc:     func() time.Time { return now },
	})

	tap := func(code uint16) {
		tr.handleFlags(code, true, false)
		tr.handleFlags(code, false, false)
	}

	// Single fn tap (e.g. macOS IME switch) must NOT toggle.
	tap(fnKeyCodeLegacy)
	if toggles != 0 {
		t.Fatalf("single tap toggled: %d", toggles)
	}

	// Another single tap after the double-tap window (>350ms) also must NOT toggle.
	now = now.Add(500 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	if toggles != 0 {
		t.Fatalf("spaced single taps toggled: %d", toggles)
	}

	// Double tap within window (legacy keycode 63) toggles once.
	now = now.Add(150 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	if toggles != 1 {
		t.Fatalf("double tap toggles = %d, want 1", toggles)
	}

	// Immediate third tap starts a fresh pair and does NOT toggle again.
	now = now.Add(100 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	if toggles != 1 {
		t.Fatalf("triple tap toggled twice: %d", toggles)
	}

	// Double tap with Globe keycode (179).
	now = now.Add(500 * time.Millisecond)
	tap(fnKeyCodeGlobe)
	now = now.Add(150 * time.Millisecond)
	tap(fnKeyCodeGlobe)
	if toggles != 2 {
		t.Fatalf("globe double tap toggles = %d, want 2", toggles)
	}

	// fn + key chord breaks a pending tap and must not toggle.
	now = now.Add(500 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	now = now.Add(100 * time.Millisecond)
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleOtherKey()
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if toggles != 2 {
		t.Fatalf("fn+key chord toggles = %d, want 2", toggles)
	}

	// fn + Ctrl + F (Ctrl released before fn) must not toggle.
	now = now.Add(500 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	now = now.Add(100 * time.Millisecond)
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleFlags(59, true, true)  // Ctrl down
	tr.handleOtherKey()             // F down
	tr.handleFlags(59, true, false) // Ctrl up while fn still held
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if toggles != 2 {
		t.Fatalf("fn+Ctrl+F toggles = %d, want 2", toggles)
	}

	// Cmd held before fn pressed must not toggle.
	now = now.Add(500 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	now = now.Add(100 * time.Millisecond)
	tr.handleFlags(55, false, true)
	tr.handleFlags(fnKeyCodeLegacy, true, true)
	tr.handleFlags(fnKeyCodeLegacy, false, true)
	tr.handleFlags(55, false, false)
	if toggles != 2 {
		t.Fatalf("Cmd+fn toggles = %d, want 2", toggles)
	}

	// Stale state recovery: a dropped fn release followed by a fresh double-tap.
	now = now.Add(500 * time.Millisecond)
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleFlags(fnKeyCodeLegacy, true, false) // missed previous release
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	now = now.Add(150 * time.Millisecond)
	tap(fnKeyCodeLegacy)
	if toggles != 3 {
		t.Fatalf("stale recovery double-tap toggles = %d, want 3", toggles)
	}
	if holdStarts != 0 || holdEnds != 0 {
		t.Fatalf("unexpected hold callbacks in toggle mode: %d / %d", holdStarts, holdEnds)
	}
}

func TestFnKeyTrackerPTT(t *testing.T) {
	recording := false
	toggles := 0
	holdArms := 0
	holdDisarms := 0
	holdStarts := 0
	holdEnds := 0
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	var pendingFn func()
	cancelled := false
	tr := newFnKeyTracker(fnKeyCallbacks{
		isPTT:        func() bool { return true },
		isRecording:  func() bool { return recording },
		onToggle:     func() { toggles++; recording = !recording },
		onHoldArm:    func() { holdArms++ },
		onHoldDisarm: func() { holdDisarms++ },
		onHoldStart:  func() { holdStarts++; recording = true },
		onHoldEnd:    func() { holdEnds++; recording = false },
		afterFunc: func(_ time.Duration, fn func()) func() {
			pendingFn = fn
			cancelled = false
			return func() { cancelled = true }
		},
		nowFunc: func() time.Time { return now },
	})

	// 1. Hold past delay arms pre-buffer on key-down, hands off to holdStart, and release ends it.
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	if holdArms != 1 || holdStarts != 0 || pendingFn == nil {
		t.Fatalf("expected armed deferred hold start, got arms=%d holdStarts=%d pending=%v", holdArms, holdStarts, pendingFn != nil)
	}
	pendingFn()
	if holdStarts != 1 || holdDisarms != 0 || !recording {
		t.Fatalf("holdStarts=%d disarms=%d recording=%v; want 1, 0, true", holdStarts, holdDisarms, recording)
	}
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if holdEnds != 1 || recording || toggles != 0 {
		t.Fatalf("after release: holdEnds=%d recording=%v toggles=%d", holdEnds, recording, toggles)
	}

	// 2. Quick IME tap before delay fires disarms pre-buffer and does not start.
	pendingFn = nil
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	stale := pendingFn
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if !cancelled || holdDisarms != 1 {
		t.Fatalf("expected hold timer cancelled and disarmed on quick release: cancelled=%v disarms=%d", cancelled, holdDisarms)
	}
	// Even if the timer callback raced and still ran, generation check ignores it.
	stale()
	if holdStarts != 1 || holdEnds != 1 || toggles != 0 {
		t.Fatalf("quick tap triggered: holdStarts=%d holdEnds=%d toggles=%d", holdStarts, holdEnds, toggles)
	}

	// 3. fn + Backspace before hold delay disarms pre-buffer and cancels timer.
	pendingFn = nil
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleOtherKey()
	if !cancelled || holdDisarms != 2 {
		t.Fatalf("expected hold timer cancelled & disarmed on fn+key chord: cancelled=%v disarms=%d", cancelled, holdDisarms)
	}
	pendingFn()
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if holdStarts != 1 || holdEnds != 1 || toggles != 0 {
		t.Fatalf("fn+key chord triggered PTT: holdStarts=%d holdEnds=%d toggles=%d", holdStarts, holdEnds, toggles)
	}

	// 4. fn + Shift before hold delay disarms pre-buffer and cancels timer.
	pendingFn = nil
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleFlags(56, true, true)
	if !cancelled || holdDisarms != 3 {
		t.Fatalf("expected hold timer cancelled & disarmed on fn+Shift: cancelled=%v disarms=%d", cancelled, holdDisarms)
	}
	pendingFn()
	tr.handleFlags(fnKeyCodeLegacy, false, true)
	if holdStarts != 1 || holdEnds != 1 || toggles != 0 {
		t.Fatalf("fn+Shift triggered PTT: holdStarts=%d holdEnds=%d toggles=%d", holdStarts, holdEnds, toggles)
	}

	// 5. Recording started externally (e.g. from menu bar) in PTT mode: double-tapping fn submits it, single tap ignores.
	recording = true
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if toggles != 0 || !recording {
		t.Fatalf("single fn tap stopped menu-started recording: toggles=%d recording=%v", toggles, recording)
	}
	now = now.Add(150 * time.Millisecond)
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.handleFlags(fnKeyCodeLegacy, false, false)
	if toggles != 1 || recording {
		t.Fatalf("double fn tap did not stop menu-started recording: toggles=%d recording=%v", toggles, recording)
	}

	// 6. reset() cancels pending timer and disarms pre-buffer cleanly.
	pendingFn = nil
	tr.handleFlags(fnKeyCodeLegacy, true, false)
	tr.reset()
	if !cancelled || holdDisarms != 4 {
		t.Fatalf("reset did not cancel & disarm pending hold: cancelled=%v disarms=%d", cancelled, holdDisarms)
	}
	pendingFn()
	if holdStarts != 1 {
		t.Fatalf("timer fired after reset: holdStarts=%d", holdStarts)
	}
}

func TestFnKeyAppPanelAndHoldCancel(t *testing.T) {
	a := newApp()
	a.releaseAvailable = true
	a.fnAvailable = true
	a.swFnKey.Set(true)

	if got := a.shortcutLabelPeek(); got != "fn" {
		t.Fatalf("shortcutLabelPeek() = %q, want fn", got)
	}

	tt := ui.NewTester(a.panelView, panelRecW, panelRecH)
	a.mode.Set(modeRecording)
	a.holding.Set(false)
	tt.Frame()
	if joined := strings.Join(tt.Texts(), " "); !strings.Contains(joined, "双击 fn 或 Enter 提交") {
		t.Errorf("toggle fn HUD hint missing 双击 fn in %q", joined)
	}

	a.talkMode.Set(1)
	a.holding.Set(true)
	tt.Frame()
	if joined := strings.Join(tt.Texts(), " "); !strings.Contains(joined, "松开 fn 转写") {
		t.Errorf("PTT fn HUD hint missing 松开 fn 转写 in %q", joined)
	}

	// Simulate cancelling via Esc while fn is held, then releasing fn: must not submit.
	a.busy = true
	a.shortcutDown = true
	a.cancelDictation()
	a.releaseFnHold()
	if a.pendingStop || a.holding.Peek() || a.shortcutDown {
		t.Fatalf("release after cancel left dirty state: pendingStop=%v holding=%v down=%v", a.pendingStop, a.holding.Peek(), a.shortcutDown)
	}

	a.swFnKey.Set(false)
	if got := a.shortcutLabelPeek(); got == "fn" || got == "" {
		t.Fatalf("shortcutLabelPeek() after disabling fn = %q", got)
	}
}

func TestSettingsViewFnKey(t *testing.T) {
	a := newApp()
	a.releaseAvailable = true
	a.fnAvailable = true
	a.mu.Lock()
	a.permStatus[permissionflow.Microphone] = permState{Status: permissionflow.Granted}
	a.permStatus[permissionflow.Accessibility] = permState{Status: permissionflow.Denied}
	a.mu.Unlock()

	tt := ui.NewTester(a.settingsView, 540, 680)
	joined := strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "使用 fn 键") {
		t.Fatalf("settings missing 使用 fn 键 in %q", joined)
	}

	// Enable fn in toggle mode with Accessibility denied.
	a.swFnKey.Set(true)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	for _, want := range []string{"使用 fn 键", "连按两下 fn 录音，再连按两下转写", "单击 🌐 / fn 仍可用于切换输入法", "如何允许监听 fn 键"} {
		if !strings.Contains(joined, want) {
			t.Errorf("fn toggle settings missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "输入监控") {
		t.Errorf("fn settings should not show InputMonitoring: %q", joined)
	}

	// Switch to PTT mode.
	a.talkMode.Set(1)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "按住 fn 录音，松开转写") || !strings.Contains(joined, "单击仍可用于切换输入法") || strings.Contains(joined, "停顿") {
		t.Errorf("fn PTT settings unexpected: %q", joined)
	}

	// Grant Accessibility: permission guidance for fn disappears.
	a.mu.Lock()
	a.permStatus[permissionflow.Accessibility] = permState{Status: permissionflow.Granted}
	a.mu.Unlock()
	a.permTick.Update(func(n int) int { return n + 1 })
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if strings.Contains(joined, "如何允许监听 fn 键") {
		t.Errorf("fn permission guide still shown after grant: %q", joined)
	}

	// Disable fn: custom shortcut prompt returns.
	a.swFnKey.Set(false)
	tt.Frame()
	joined = strings.Join(tt.Texts(), " ")
	if !strings.Contains(joined, "按 Esc 取消录音") {
		t.Errorf("disabling fn did not restore custom shortcut row: %q", joined)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("settingsView fn untracked signal reads: %v", u)
	}
	if se := tt.StaticEffects(); len(se) > 0 {
		t.Errorf("settingsView fn static effects: %v", se)
	}
}
