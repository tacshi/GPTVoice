package main

import (
	"log"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/updater"
)

func updaterPlugin() mygo.Plugin {
	return updater.New(updater.Options{
		Language:    "zh-Hans",
		ErrorDetail: formatUpdateError,
	})
}

func formatUpdateError(err error) string {
	if err == nil {
		return ""
	}
	log.Println("updater:", err)
	msg := err.Error()
	for _, prefix := range []string{
		"mygo: checking for updates: ",
		"mygo: installing the update: ",
		"mygo: ",
	} {
		msg = strings.TrimPrefix(msg, prefix)
	}
	return truncateRunes(strings.TrimSpace(msg), 160)
}

func (a *app) setupUpdater() {
	a.checkUpdatesFn = updater.CheckForUpdates
	a.updateAvailable = updater.AvailableVersion()

	updater.OnChange(func() {
		a.updateAvailable = updater.AvailableVersion()
		a.rebuildTrayMenu()
	})
	updater.OnInstalled(func() {
		a.updateInstalled = true
		if v := updater.AvailableVersion(); v != "" {
			a.updateAvailable = v
		}
		a.rebuildTrayMenu()
	})

	if v := mygo.Updater.RolledBack(); v != "" {
		log.Printf("updater: rolled back update %s after startup failure", v)
	}
	// GPTVoice is a menu bar app that normally opens no window at launch, so
	// confirm startup explicitly once the tray and shortcuts are ready.
	mygo.Updater.ConfirmStart()
	a.rebuildTrayMenu()
}

func (a *app) updateMenuLabel() string {
	if a.updateInstalled {
		if a.updateAvailable != "" {
			return "重启以更新到 " + a.updateAvailable + "…"
		}
		return "重启以完成更新…"
	}
	if a.updateAvailable != "" {
		return "发现新版本 " + a.updateAvailable + "…"
	}
	return "检查更新…"
}

func (a *app) checkForUpdates() {
	if a.checkUpdatesFn != nil {
		a.checkUpdatesFn()
	}
}
