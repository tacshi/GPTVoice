package main

import (
	"context"
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func controlGuide(version string) (string, []string) {
	var major, minor int
	_, _ = fmt.Sscanf(version, "%d.%d", &major, &minor)
	if major > 27 || major == 27 && minor >= 3 {
		return "System & App Protection Override", []string{
			"点列表下方的 ＋，在 Recently Requested 中选 GPTVoice。找不到时点 Choose App… 手动添加。",
			"要在所有应用中粘贴，选 Override System Protections。此授权允许 GPTVoice 控制其他应用并访问其数据。",
			"阅读系统警告后，若同意，逐项点 OK，再点 Allow System & App Protection Override。",
			"用触控 ID 或密码确认修改。"}
	}
	name := "辅助功能"
	if major >= 27 {
		name = "Device Control and Data Access"
	}
	return name, []string{"打开 GPTVoice 旁的开关。找不到时点 ＋ 添加 GPTVoice。", "按提示用触控 ID 或密码确认。"}
}

func (a *app) permissionRow(p permissionflow.Permission) {
	if p == permissionflow.Accessibility {
		a.accessibilityRow("paste", "暂时只复制文字，按 ⌘V 粘贴。", "如何允许自动粘贴")
		return
	}
	a.renderPermissionRow(p, string(p), "麦克风", "允许 GPTVoice 录制你说的话。", "")
}

func (a *app) accessibilityRow(keySuffix, desc, guideTitle string) {
	a.renderPermissionRow(permissionflow.Accessibility, string(permissionflow.Accessibility)+"-"+keySuffix, "需要系统授权", desc, guideTitle)
}

func (a *app) renderPermissionRow(p permissionflow.Permission, keySuffix, title, desc, guideTitle string) {
	a.mu.Lock()
	st := a.permStatus[p]
	a.mu.Unlock()
	mic := p == permissionflow.Microphone
	if st.Status == permissionflow.Granted {
		if mic {
			ui.Text("麦克风已允许").Style(setRowSub)
		}
		return
	}
	if st.Failed {
		desc = "无法检查权限，请在系统设置中确认。"
	}
	first := mic && st.Status == permissionflow.NotDetermined
	label := "打开系统设置"
	if first {
		label = "允许录音"
	}
	if mic && !first && !st.Failed {
		desc = "在「隐私与安全性」的「麦克风」中打开 GPTVoice。"
	}
	expanded := ui.NewSignal(false)
	busy := ui.NewSignal(false)
	failure := ui.NewSignal("")
	ui.Row().Style(setRowBetween).Children(func() {
		ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
			ui.Text(title).Style(setRowTitle)
			ui.Text(desc).Style(setRowSub)
		})
		ui.Button(label).Key("perm-" + keySuffix).Disabled(busy).OnClick(func() {
			if !mic {
				expanded.Set(true)
			}
			busy.Set(true)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
				defer cancel()
				status, err := permissionflow.Request(ctx, p)
				if !first && status != permissionflow.Granted {
					err = permissionflow.OpenSettings(p)
				}
				a.runOnMain(func() {
					busy.Set(false)
					if err != nil {
						failure.Set("请手动打开「系统设置」→「隐私与安全性」。")
					}
				})
				a.refreshPermsAsync()
			}()
		})
	})
	ui.Show(func() bool { return failure.Get() != "" }, func() { ui.Text(failure).Style(setErrText) })
	if !mic && guideTitle != "" {
		pane, steps := controlGuide(systemVersion())
		ui.Collapsible(guideTitle, expanded, func() {
			ui.Column().Style(s.Gap(8), s.Width(s.Fill)).Children(func() {
				ui.Text("隐私与安全性 → " + pane).Style(setRowTitle)
				for i, line := range steps {
					ui.Text(fmt.Sprintf("%d.  %s", i+1, line)).Style(setRowSub)
				}
			})
		})
	}
}
