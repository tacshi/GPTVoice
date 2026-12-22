package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestUpdaterPluginConfig(t *testing.T) {
	p := updaterPlugin()
	if p.Name != "updater" {
		t.Fatalf("plugin name = %q, want updater", p.Name)
	}
	if p.Setup == nil {
		t.Fatal("updater plugin missing Setup")
	}
}

func TestUpdateMenuLabel(t *testing.T) {
	a := newApp()
	if got := a.updateMenuLabel(); got != "检查更新…" {
		t.Errorf("idle label = %q, want 检查更新…", got)
	}

	a.updateAvailable = "0.2.0"
	if got := a.updateMenuLabel(); got != "发现新版本 0.2.0…" {
		t.Errorf("available label = %q, want 发现新版本 0.2.0…", got)
	}

	a.updateInstalled = true
	if got := a.updateMenuLabel(); got != "重启以更新到 0.2.0…" {
		t.Errorf("installed label = %q, want 重启以更新到 0.2.0…", got)
	}

	a.updateAvailable = ""
	if got := a.updateMenuLabel(); got != "重启以完成更新…" {
		t.Errorf("installed without version label = %q, want 重启以完成更新…", got)
	}
}

func TestCheckForUpdatesHook(t *testing.T) {
	a := newApp()
	// Nil hook must be a safe no-op.
	a.checkForUpdates()

	called := false
	a.checkUpdatesFn = func() { called = true }
	a.checkForUpdates()
	if !called {
		t.Fatal("checkForUpdates did not invoke hook")
	}
}

func TestFormatUpdateError(t *testing.T) {
	if got := formatUpdateError(nil); got != "" {
		t.Errorf("nil error formatted as %q", got)
	}
	got := formatUpdateError(errors.New("mygo: checking for updates: GET https://github.com: 502 Bad Gateway"))
	if strings.HasPrefix(got, "mygo:") {
		t.Errorf("formatUpdateError did not strip mygo prefix: %q", got)
	}
	if !strings.Contains(got, "502 Bad Gateway") {
		t.Errorf("formatUpdateError lost detail: %q", got)
	}
	longErr := errors.New(strings.Repeat("a", 200))
	if trunc := formatUpdateError(longErr); len([]rune(trunc)) > 161 {
		t.Errorf("formatUpdateError did not truncate: len=%d", len([]rune(trunc)))
	}
}

func TestMygoJSONUpdatesConfig(t *testing.T) {
	data, err := os.ReadFile("mygo.json")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Updates struct {
			PublicKey string `json:"publicKey"`
			GitHub    string `json:"github"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Updates.GitHub != "tacshi/GPTVoice" {
		t.Errorf("updates.github = %q, want tacshi/GPTVoice", cfg.Updates.GitHub)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cfg.Updates.PublicKey))
	if err != nil {
		t.Fatalf("updates.publicKey invalid base64: %v", err)
	}
	if len(raw) != ed25519.PublicKeySize {
		t.Errorf("updates.publicKey len = %d, want %d", len(raw), ed25519.PublicKeySize)
	}
}
