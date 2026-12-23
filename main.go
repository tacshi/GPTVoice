package main

import (
	"context"
	"image/color"
	"io"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/audio"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/plugins/permissionflow"
	"github.com/egoist/mygo/ui"
)

type permState struct {
	Status permissionflow.Status
	Failed bool
}

var langCodes = []string{"", "zh", "en"}

func langToIdx(code string) int {
	for i, c := range langCodes {
		if c == code {
			return i
		}
	}
	return 0
}

func idxToLang(idx int) string {
	if idx >= 0 && idx < len(langCodes) {
		return langCodes[idx]
	}
	return ""
}

type app struct {
	panel       *mygo.Window
	settingsWin *mygo.Window
	tray        *mygo.Tray

	trayIconIdle []byte
	trayIconRec  []byte

	// Panel UI signals (main thread only)
	mode             *ui.Signal[panelMode]
	elapsedSec       *ui.Signal[int]
	transcribeTenths *ui.Signal[int]
	peakTick         *ui.Signal[int]
	speaking         *ui.Signal[bool]
	liveText         *ui.Signal[string]
	streamPending    *ui.Signal[int]
	statusMsg        *ui.Signal[string]
	panelW           int
	panelH           int

	// Settings UI signals (main thread only)
	page             *ui.Signal[int]
	talkMode         *ui.Signal[int]
	holding          *ui.Signal[bool]
	releaseAvailable bool
	fnAvailable      bool
	shortcutDown     bool
	swFnKey          *ui.Signal[bool]
	shortcut         *ui.Signal[ui.KeyShortcut]
	shortcutErr      *ui.Signal[string]
	fnMonitor        io.Closer
	fnTracker        *fnKeyTracker
	deviceID         *ui.Signal[string]
	devices          *ui.Signal[[]audiocapture.Device]
	micTesting       *ui.Signal[bool]
	micLevel         *ui.Signal[float64]
	langIdx          *ui.Signal[int]
	swAutoPaste      *ui.Signal[bool]
	swRestore        *ui.Signal[bool]
	swSpace          *ui.Signal[bool]
	swSilence        *ui.Signal[bool]
	swStream         *ui.Signal[bool]
	swRefine         *ui.Signal[bool]
	refineModel      *ui.Signal[string]
	refineGlossary   *ui.Signal[string]
	models           *ui.Signal[[]codexModel]
	testingTrans     *ui.Signal[bool]
	testText         *ui.Signal[string]
	testOK           *ui.Signal[bool]
	authTick         *ui.Signal[int]
	permTick         *ui.Signal[int]
	historySig       *ui.Signal[[]historyEntry]
	copiedID         *ui.Signal[int64]

	// Updater state (main thread only)
	updateAvailable string
	updateInstalled bool
	checkUpdatesFn  func()

	mu              sync.Mutex
	set             appSettings
	cachedModels    []codexModel
	registeredAccel string
	history         []historyEntry
	permStatus      map[permissionflow.Permission]permState

	rec         *audiocapture.Recorder
	preBuf      *fnPreBuffer
	cancelFn    context.CancelFunc
	busy        bool
	cancelled   bool
	pendingStop bool
	gen         int
	peaks       []audio.Peak

	micTestCancel context.CancelFunc
	micTestRec    *audiocapture.Recorder
	micTestGen    int
}

func newApp() *app {
	set := loadSettings()
	var sc ui.KeyShortcut
	if set.Accelerator != "" {
		if parsed, err := ui.ParseKeyShortcut(set.Accelerator); err == nil {
			sc = parsed
		}
	}
	if sc.IsZero() && (set.Accelerator != "" || !set.ShortcutCleared) {
		sc = ui.KeyShortcut{Mods: ui.Alt | ui.Super, Key: ui.KeySpace}
		set.Accelerator = sc.Accelerator()
	}
	hist := loadHistory()

	a := &app{
		mode:             ui.NewSignal(modeIdle),
		elapsedSec:       ui.NewSignal(0),
		transcribeTenths: ui.NewSignal(0),
		peakTick:         ui.NewSignal(0),
		speaking:         ui.NewSignal(false),
		liveText:         ui.NewSignal(""),
		streamPending:    ui.NewSignal(0),
		statusMsg:        ui.NewSignal(""),

		page:        ui.NewSignal(0),
		talkMode:    ui.NewSignal(0),
		holding:     ui.NewSignal(false),
		swFnKey:     ui.NewSignal(set.UseFnKey),
		shortcut:    ui.NewSignal(sc),
		shortcutErr: ui.NewSignal(""),
		deviceID:    ui.NewSignal(set.DeviceID),
		devices: ui.NewSignalFunc([]audiocapture.Device(nil), func(a, b []audiocapture.Device) bool {
			return slices.Equal(a, b)
		}),
		micTesting:     ui.NewSignal(false),
		micLevel:       ui.NewSignal(0.0),
		langIdx:        ui.NewSignal(langToIdx(set.Language)),
		swAutoPaste:    ui.NewSignal(set.AutoPaste),
		swRestore:      ui.NewSignal(set.RestoreClipboard),
		swSpace:        ui.NewSignal(set.TrailingSpace),
		swSilence:      ui.NewSignal(set.SilenceAutoStop),
		swStream:       ui.NewSignal(set.StreamMode),
		swRefine:       ui.NewSignal(set.RefineOutput),
		refineModel:    ui.NewSignal(set.RefineModel),
		refineGlossary: ui.NewSignal(set.RefineGlossary),
		models: ui.NewSignalFunc([]codexModel(nil), func(a, b []codexModel) bool {
			return slices.Equal(a, b)
		}),
		testingTrans: ui.NewSignal(false),
		testText:     ui.NewSignal(""),
		testOK:       ui.NewSignal(false),
		authTick:     ui.NewSignal(0),
		permTick:     ui.NewSignal(0),
		historySig: ui.NewSignalFunc(append([]historyEntry(nil), hist...), func(a, b []historyEntry) bool {
			return slices.Equal(a, b)
		}),
		copiedID: ui.NewSignal(int64(0)),

		set:        set,
		history:    hist,
		permStatus: map[permissionflow.Permission]permState{},
	}
	a.fnTracker = newFnKeyTracker(fnKeyCallbacks{
		isPTT:        func() bool { return a.talkMode.Peek() == 1 },
		isRecording:  func() bool { return a.mode.Peek() == modeRecording },
		onToggle:     a.toggleDictation,
		onHoldArm:    a.armFnHold,
		onHoldDisarm: a.disarmFnHold,
		onHoldStart:  a.pressFnHold,
		onHoldEnd:    a.releaseFnHold,
		afterFunc: func(d time.Duration, fn func()) func() {
			t := time.AfterFunc(d, func() {
				a.runOnMain(fn)
			})
			return func() { t.Stop() }
		},
	})
	return a
}

func (a *app) loadDevices() {
	devs, err := audiocapture.Devices()
	if err != nil {
		log.Println("devices:", err)
	}
	var mics []audiocapture.Device
	for _, d := range devs {
		if d.Kind != audiocapture.KindSystem {
			mics = append(mics, d)
		}
	}
	a.runOnMain(func() {
		a.devices.Set(mics)
	})
}

func (a *app) loadModels() {
	models, err := fetchCodexModels(context.Background())
	if err != nil {
		log.Println("models:", err)
		return
	}
	a.mu.Lock()
	a.cachedModels = append([]codexModel(nil), models...)
	a.mu.Unlock()
	a.runOnMain(func() {
		a.models.Set(models)
	})
}

func (a *app) autoRefineModel() string {
	a.mu.Lock()
	models := append([]codexModel(nil), a.cachedModels...)
	a.mu.Unlock()
	return pickAutoRefineModel(models).Slug
}

func (a *app) recordHistory(text string) {
	entry := historyEntry{
		ID:   time.Now().UnixNano(),
		Text: text,
		At:   time.Now().Unix(),
	}
	a.mu.Lock()
	a.history = append([]historyEntry{entry}, a.history...)
	if len(a.history) > 20 {
		a.history = a.history[:20]
	}
	hist := append([]historyEntry(nil), a.history...)
	a.mu.Unlock()

	saveHistory(hist)
	a.runOnMain(func() {
		a.historySig.Set(hist)
		a.rebuildTrayMenu()
	})
}

func (a *app) clearHistory() {
	a.mu.Lock()
	a.history = nil
	a.mu.Unlock()
	saveHistory(nil)
	a.historySig.Set(nil)
	a.rebuildTrayMenu()
}

func (a *app) showSettings() {
	if a.settingsWin == nil {
		win := mygo.NewWindow(mygo.WindowOptions{
			Title:     "GPTVoice 设置",
			Width:     560,
			Height:    720,
			MinWidth:  520,
			MinHeight: 500,
			StateKey:  "settings",
			Content:   ui.View(a.settingsView),
		})
		win.OnClosed(func() {
			a.stopMicTest()
			if a.settingsWin == win {
				a.settingsWin = nil
			}
		})
		a.settingsWin = win
	}
	a.authTick.Update(func(n int) int { return n + 1 })
	go a.refreshPermsAsync()
	go a.loadDevices()
	go a.loadModels()
	a.settingsWin.Show()
	a.settingsWin.Focus()
}

func (a *app) updateTrayState(m panelMode) {
	if a.tray == nil {
		return
	}
	switch m {
	case modeRecording:
		if len(a.trayIconRec) > 0 {
			_ = a.tray.SetIcon(a.trayIconRec, false)
		}
		a.tray.SetToolTip("GPTVoice — 正在录音")
	case modeTranscribing:
		if len(a.trayIconIdle) > 0 {
			_ = a.tray.SetIcon(a.trayIconIdle, true)
		}
		a.tray.SetToolTip("GPTVoice — 正在转写…")
	case modeRefining:
		if len(a.trayIconIdle) > 0 {
			_ = a.tray.SetIcon(a.trayIconIdle, true)
		}
		a.tray.SetToolTip("GPTVoice — 正在润色…")
	default:
		if len(a.trayIconIdle) > 0 {
			_ = a.tray.SetIcon(a.trayIconIdle, true)
		}
		a.tray.SetToolTip("GPTVoice")
	}
	a.rebuildTrayMenu()
}

func (a *app) usingFnGet() bool {
	return a.fnAvailable && a.swFnKey.Get()
}

func (a *app) usingFnPeek() bool {
	return a.fnAvailable && a.swFnKey.Peek()
}

func (a *app) shortcutLabelGet() string {
	if a.usingFnGet() {
		return "fn"
	}
	return a.shortcut.Get().String()
}

func (a *app) shortcutLabelPeek() string {
	if a.usingFnPeek() {
		return "fn"
	}
	return a.shortcut.Peek().String()
}

func (a *app) stopFnMonitor() {
	if a.fnTracker != nil {
		a.fnTracker.reset()
	}
	if a.fnMonitor != nil {
		_ = a.fnMonitor.Close()
		a.fnMonitor = nil
	}
}

func (a *app) unregisterGlobalShortcut() {
	a.mu.Lock()
	reg := a.registeredAccel
	a.registeredAccel = ""
	a.mu.Unlock()
	if reg != "" {
		mygo.GlobalShortcut.Unregister(reg)
	}
}

func (a *app) applyShortcut() {
	a.stopFnMonitor()
	a.unregisterGlobalShortcut()
	a.shortcutErr.Set("")
	if a.panel == nil {
		a.rebuildTrayMenu()
		return
	}

	if a.usingFnPeek() {
		mon, err := installFnMonitor(a.fnTracker)
		if err != nil {
			log.Println("fn monitor:", err)
			a.shortcutErr.Set("无法启用 fn 键监听")
		} else {
			a.fnMonitor = mon
		}
		a.rebuildTrayMenu()
		return
	}

	cur := a.shortcut.Peek()
	if accel := cur.Accelerator(); accel != "" {
		if err := mygo.GlobalShortcut.Register(accel, a.pressShortcut); err != nil {
			log.Println("global shortcut:", err)
			a.shortcutErr.Set("请换一个快捷键，无法使用 " + cur.String())
		} else {
			a.mu.Lock()
			a.registeredAccel = accel
			a.mu.Unlock()
		}
	}
	a.rebuildTrayMenu()
}

func (a *app) rebuildTrayMenu() {
	if a.tray == nil {
		return
	}
	m := a.mode.Peek()
	label := a.shortcutLabelPeek()

	primaryLabel := "开始听写"
	primaryClick := func(*mygo.MenuItem, *mygo.Window) { a.toggleDictation() }
	switch m {
	case modeRecording:
		primaryLabel = "停止并提交"
	case modeTranscribing:
		primaryLabel = "取消转写"
		primaryClick = func(*mygo.MenuItem, *mygo.Window) { a.cancelDictation() }
	case modeRefining:
		primaryLabel = "取消润色"
		primaryClick = func(*mygo.MenuItem, *mygo.Window) { a.cancelDictation() }
	}
	if label != "" && a.shortcutErr.Peek() == "" && !isProcessingMode(m) {
		// Show the shortcut as text only. Setting MenuItem.Accelerator
		// to the same keys as the global shortcut risks a double toggle
		// (menu key equivalent + global hotkey) while the app is active.
		if a.talkMode.Peek() == 1 {
			if m != modeRecording {
				primaryLabel += "  按住 " + label
			}
		} else if a.usingFnPeek() {
			primaryLabel += "  双击 " + label
		} else {
			primaryLabel += "  " + label
		}
	}

	a.mu.Lock()
	hist := append([]historyEntry(nil), a.history...)
	a.mu.Unlock()

	var histItems []*mygo.MenuItem
	if len(hist) == 0 {
		histItems = []*mygo.MenuItem{{Label: "暂无记录", Disabled: true}}
	} else {
		limit := min(8, len(hist))
		for i := 0; i < limit; i++ {
			txt := hist[i].Text
			histItems = append(histItems, &mygo.MenuItem{
				Label: truncateRunes(txt, 36),
				Click: func(*mygo.MenuItem, *mygo.Window) {
					mygo.Clipboard.WriteText(txt)
				},
			})
		}
	}

	a.tray.SetMenu(mygo.NewMenu([]*mygo.MenuItem{
		{
			Label: primaryLabel,
			Click: primaryClick,
		},
		{
			Label:   "最近转写（点击复制）",
			Submenu: histItems,
		},
		mygo.Separator(),
		{
			Label: "打开设置…",
			Click: func(*mygo.MenuItem, *mygo.Window) { a.showSettings() },
		},
		{
			Label: a.updateMenuLabel(),
			Click: func(*mygo.MenuItem, *mygo.Window) { a.checkForUpdates() },
		},
		mygo.Separator(),
		{Role: mygo.RoleQuit, Label: "退出 GPTVoice"},
	}))
}

func (a *app) setup() {
	a.trayIconIdle = renderTrayIconPNG(svgVoice, 36, color.Black)
	a.trayIconRec = renderTrayIconPNG(svgVoice, 36, color.RGBA{255, 69, 58, 255})

	a.panel = mygo.NewWindow(mygo.WindowOptions{
		Title:        "GPTVoice",
		Panel:        true,
		Hidden:       true,
		Frameless:    true,
		Transparent:  true,
		Vibrancy:     mygo.VibrancyHUD,
		CornerRadius: 28,
		Width:        panelRecW,
		Height:       panelRecH,
		Content:      ui.View(a.panelView),
	})
	a.panel.OnClose(func(e *mygo.CloseEvent) {
		if !e.Quitting {
			e.PreventDefault()
			a.cancelDictation()
		}
	})

	if err := installRelease(a.releaseShortcut); err == nil {
		a.releaseAvailable = true
		if a.set.PushToTalk {
			a.talkMode.Set(1)
		}
	} else {
		log.Println(err)
	}
	a.fnAvailable = fnKeySupported()
	if !a.fnAvailable {
		a.swFnKey.Set(false)
	}
	a.applyShortcut()

	tray, err := mygo.NewTray(mygo.TrayOptions{
		ID:             "gptvoice-main",
		Icon:           a.trayIconIdle,
		IconIsTemplate: true,
		ToolTip:        "GPTVoice",
	})
	if err != nil {
		log.Println("tray:", err)
	} else {
		a.tray = tray
		a.rebuildTrayMenu()
	}
	a.setupUpdater()
	if readAuthDisplay().State == authOK {
		go a.loadModels()
	}

	if !permissionflow.Allowed(permissionflow.Microphone) || a.shortcutErr.Peek() != "" || readAuthDisplay().State == authError {
		a.showSettings()
	}
}

func main() {
	a := newApp()
	mygo.Use(updaterPlugin())
	mygo.App.SetActivationPolicy(mygo.ActivationPolicyAccessory)
	mygo.App.OnWindowAllClosed(func() {})
	mygo.App.WhenReady(a.setup)
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
