<p align="center">
  <img src="resources/icon.png" width="128" height="128" alt="GPTVoice">
</p>

<h1 align="center">GPTVoice</h1>

<p align="center">
  Menu bar voice dictation for macOS and Windows, using ChatGPT transcription through your Codex login.
</p>

<p align="center">
  <a href="https://github.com/tacshi/GPTVoice/releases/latest">Download</a> ·
  <a href="#install">Install</a> ·
  <a href="#build-and-release">Build and release</a>
</p>

<p align="center">
  <a href="https://github.com/tacshi/GPTVoice/releases/latest"><img src="https://img.shields.io/github/v/release/tacshi/GPTVoice?sort=semver&label=release" alt="Latest release"></a>
  <a href="#requirements"><img src="https://img.shields.io/badge/macOS-arm64%20%7C%20x64%20%7C%20universal-000000?logo=apple&logoColor=white" alt="macOS"></a>
  <a href="#requirements"><img src="https://img.shields.io/badge/Windows-x64%20%7C%20arm64-0078D4?logo=windows&logoColor=white" alt="Windows"></a>
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.27-00ADD8?logo=go&logoColor=white" alt="Go 1.27"></a>
  <a href="https://github.com/egoist/mygo"><img src="https://img.shields.io/badge/built%20with-MyGo-F2545B" alt="Built with MyGo"></a>
</p>

GPTVoice sits in the menu bar or system tray and opens a small floating pill
when you trigger its shortcut. Speak, stop, and it sends the recording to
ChatGPT's dictation endpoint using the session already stored by Codex in
`~/.codex/auth.json` — no separate API key to manage. On macOS it pastes the
result straight into the active app and restores your previous clipboard; on
Windows it copies the text to the clipboard.

The app is written in Go with [MyGo](https://github.com/egoist/mygo), which
draws the UI natively on the GPU without an embedded web view.

## Features

- **Global shortcut** (`⌥⌘Space` by default, configurable in Settings):
  press to start and stop, or hold-to-talk on macOS (including the macOS `fn` /
  Globe key for both toggle and push-to-talk). Press `Esc` to cancel or `Enter`
  to submit early.
- **Silence auto-stop**: in toggle mode, optionally stop and transcribe after
  1.2 seconds of silence.
- **Instant streaming preview**: optionally stream audio to ChatGPT's live
  dictation stream as you speak so words appear in the HUD in real time,
  falling back to a full-recording upload if streaming is unavailable.
- **Floating HUD**: live audio waveform, elapsed recording, transcription, and
  refinement timers, and status feedback without stealing focus longer than needed.
- **Lightweight AI refinement**: optionally refines transcripts with a fast
  lightweight Codex model (auto-selected from your ChatGPT Codex catalog, e.g.
  `GPT-6-Luna`, with custom glossary support) to fix obvious misrecognitions
  and remove filler words or silence hallucinations, falling back to the raw
  transcript on error.
- **Auto-paste on macOS**: hides the pill, sends `⌘V` through CoreGraphics,
  and optionally restores the previous clipboard contents and appends a
  trailing space.
- **Audio & language controls**: pick an input device, test microphone levels
  live in Settings, and choose automatic detection, Chinese, or English.
- **Recent history**: keeps the last 20 transcriptions locally in the tray
  menu and Settings for one-click copy.
- **Proxy aware**: respects `HTTPS_PROXY`, `HTTP_PROXY`, and `ALL_PROXY`, and
  falls back to macOS System Settings proxy configuration when launched as a
  `.app` bundle.
- **Auto-updates**: checks GitHub Releases daily in the background (or on
  demand from the tray menu's **检查更新…**), verifies signed archives and
  delta updates, and can optionally download and install future updates
  automatically.

## Requirements

- macOS (Apple silicon or Intel) or Windows (`x64` or `arm64`).
- A ChatGPT account signed in via Codex (`~/.codex/auth.json`). GPTVoice only
  reads this file and never modifies it; Codex handles token refresh.
- On macOS: Microphone permission, plus Accessibility / System & App
  Protection Override permission if you want automatic paste or the global `fn`
  key shortcut.
- To build from source: Go 1.27.5 or later (no cgo required), and NSIS
  (`brew install makensis`) for Windows installers.

## Install

Download the macOS disk image (`arm64`, `amd64`, or universal) or Windows
installer (`amd64` or `arm64`) from the
[latest release](https://github.com/tacshi/GPTVoice/releases/latest).

Windows installers are not code-signed yet, so SmartScreen may warn on first
run.

## Run from source

```bash
git clone https://github.com/tacshi/GPTVoice.git
cd GPTVoice
go tool mygo dev
```

Run tests with:

```bash
go test ./...
```

## Build and release

Release builds run on macOS and produce installers for both macOS and Windows
unless `--mac` or `--win` selects one:

| Script | What it does |
| --- | --- |
| `scripts/build-debug.sh` | Builds a local debug copy into `build/debug` |
| `scripts/build-release.sh [--mac] [--win] [--arch …] [<version>]` | Builds signed and notarized macOS disk images (`arm64`, `x64`, `universal`), Windows NSIS installers (`x64`, `arm64`), and signed auto-update archives/deltas/manifests into `build/release` |
| `scripts/publish.sh <version> [--mac\|--win] [--allow-partial] [--dry-run]` | Checks the checkout and toolchain, drafts or reads release notes from `CHANGELOG.md`, builds and uploads installers, update archives/deltas/manifests, and `SHA256SUMS` to a draft GitHub release, tags `v<version>`, and publishes it |

Run any script with `--help` for its full flags. macOS release builds sign
with `DEVELOPER_ID_APPLICATION` (or the sole Developer ID Application
certificate in your keychain) and notarize using `GPTVOICE_NOTARY_PROFILE`
(falling back to `LEAFLET_NOTARY_PROFILE`, then `Leaflet`). Signed auto-update
manifests and archives use `MYGO_UPDATER_PRIVATE_KEY` or the key file at
`GPTVOICE_UPDATER_KEY_FILE` (defaulting to
`~/Library/Application Support/mygo/update-keys/GPTVoice/mygo-update.key`).
Use `--skip-notarize` for a signed local build or `-sign -` for an ad-hoc
build. Windows installers need NSIS (`brew install makensis`).

## Known limitations

- Push-to-talk key release handling (`shortcut_darwin.go`) and simulated
  `⌘V` paste (`paste_darwin.go`) are implemented for macOS only; Windows uses
  toggle mode and copies the transcript to the clipboard.
- Authentication requires an existing Codex login in `~/.codex/auth.json`;
  there is no standalone sign-in flow or API key option.
- The in-app interface is currently in Simplified Chinese.
