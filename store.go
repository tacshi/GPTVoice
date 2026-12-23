package main

import (
	"time"

	"github.com/egoist/mygo/plugins/preferences"
)

type appSettings struct {
	ShortcutCleared  bool   `json:"shortcutCleared,omitempty"`
	PushToTalk       bool   `json:"pushToTalk"`
	UseFnKey         bool   `json:"useFnKey,omitempty"`
	Accelerator      string `json:"accelerator"`
	DeviceID         string `json:"deviceID"`
	Language         string `json:"language"` // "" = 自动, "zh", "en"
	AutoPaste        bool   `json:"autoPaste"`
	RestoreClipboard bool   `json:"restoreClipboard"`
	TrailingSpace    bool   `json:"trailingSpace"`
	SilenceAutoStop  bool   `json:"silenceAutoStop"`
	StreamMode       bool   `json:"streamMode"`
	RefineOutput     bool   `json:"refineOutput"`
	RefineModel      string `json:"refineModel,omitempty"`    // "" = 自动轻量模型
	RefineGlossary   string `json:"refineGlossary,omitempty"` // 逗号分隔常用词与术语
}

type historyEntry struct {
	ID   int64  `json:"id"`
	Text string `json:"text"`
	At   int64  `json:"at"` // unix seconds; 0 if migrated from legacy string history
}

func defaultSettings() appSettings {
	return appSettings{
		AutoPaste:        true,
		RestoreClipboard: true,
		TrailingSpace:    true,
		StreamMode:       true,
		RefineOutput:     true,
	}
}

func loadSettings() appSettings {
	set := defaultSettings()
	preferences.Get("settings", &set)
	return set
}

func saveSettings(set appSettings) {
	_ = preferences.Set("settings", set)
}

func loadHistory() []historyEntry {
	var v2 []historyEntry
	// A present-but-empty V2 (e.g. after the user cleared history) must
	// win over the legacy key, or cleared entries would resurrect.
	if preferences.Get("historyV2", &v2) {
		return v2
	}
	// Migrate legacy []string history transparently.
	var legacy []string
	if preferences.Get("history", &legacy) {
		return migrateLegacyHistory(legacy)
	}
	return nil
}

func migrateLegacyHistory(legacy []string) []historyEntry {
	out := make([]historyEntry, 0, len(legacy))
	base := time.Now().UnixNano()
	for i, text := range legacy {
		if text == "" {
			continue
		}
		out = append(out, historyEntry{
			ID:   base - int64(i),
			Text: text,
			At:   0,
		})
	}
	return out
}

func saveHistory(h []historyEntry) {
	_ = preferences.Set("historyV2", h)
	// Drop the legacy key so a cleared history cannot resurrect on
	// the next launch through the migration path above.
	_ = preferences.Delete("history")
}
