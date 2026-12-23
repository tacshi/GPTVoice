package main

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/audiocapture"
	"github.com/egoist/mygo/plugins/permissionflow"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

var (
	setPageStyle = s.Of(
		s.Width(s.Fill),
		s.Height(s.Fill),
		s.Background(s.Palette.Background),
	)
	setScrollBody = s.Of(
		s.Width(s.Fill),
		s.Padding(20),
		s.Gap(18),
	)
	setSectionTitle = s.Of(
		s.FontSize(12),
		s.FontWeight(s.Semibold),
		s.TextColor(s.Palette.TextMuted),
		s.PaddingLeft(4),
	)
	setCardStyle = s.Of(
		s.Width(s.Fill),
		s.Background(s.Palette.Surface),
		s.BorderWidth(1),
		s.BorderColor(s.Palette.Border),
		s.Radius(10),
		s.Padding(14),
		s.Gap(12),
	)
	setRowBetween = s.Of(
		s.Width(s.Fill),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(12),
	)
	setRowTitle = s.Of(
		s.FontSize(13.5),
		s.FontWeight(s.Medium),
		s.TextColor(s.Palette.Text),
	)
	setRowSub = s.Of(
		s.FontSize(12),
		s.TextColor(s.Palette.TextMuted),
	)
	setErrText = s.Of(
		s.FontSize(12),
		s.TextColor(s.Palette.Danger),
	)
	setHistItemStyle = s.Of(
		s.Width(s.Fill),
		s.PaddingX(10),
		s.PaddingY(8),
		s.Radius(7),
		s.Align(s.Center),
		s.Justify(s.SpaceBetween),
		s.Gap(10),
		s.Hover(s.Background(s.Palette.SurfaceHover)),
		s.Pressed(s.Background(s.Palette.SurfacePressed)),
	)
)

// persist reads all settings signals on the main thread and writes them to preferences.
func (a *app) persist() {
	accel := a.shortcut.Peek().Accelerator()
	a.mu.Lock()
	a.set.Accelerator = accel
	a.set.ShortcutCleared = accel == ""
	if a.releaseAvailable {
		a.set.PushToTalk = a.talkMode.Peek() == 1
	}
	if a.fnAvailable {
		a.set.UseFnKey = a.swFnKey.Peek()
	}
	a.set.DeviceID = a.deviceID.Peek()
	a.set.Language = idxToLang(a.langIdx.Peek())
	a.set.AutoPaste = a.swAutoPaste.Peek()
	a.set.RestoreClipboard = a.swRestore.Peek()
	a.set.TrailingSpace = a.swSpace.Peek()
	a.set.SilenceAutoStop = a.swSilence.Peek()
	a.set.StreamMode = a.swStream.Peek()
	a.set.RefineOutput = a.swRefine.Peek()
	a.set.RefineModel = a.refineModel.Peek()
	a.set.RefineGlossary = strings.TrimSpace(a.refineGlossary.Peek())
	set := a.set
	a.mu.Unlock()
	saveSettings(set)
}

func (a *app) handleShortcutRecording(on bool) {
	if on {
		a.releaseShortcut()
		a.stopFnMonitor()
		a.unregisterGlobalShortcut()
		a.shortcutErr.Set("")
		return
	}

	// Recording stopped (either new shortcut chosen, cleared, or cancelled via Esc).
	// Always re-register whatever shortcut is currently active in the signal.
	a.applyShortcut()
	a.persist()
}

func (a *app) settingsView() {
	// Stop live mic preview automatically if the settings view is torn down.
	ui.OnCleanup(func() {
		a.stopMicTest()
	})

	// Reactive persistence watchers (only active while settings window exists).
	ui.Watch(func() string { return a.deviceID.Get() }, func(_, _ string) {
		a.persist()
		if a.micTesting.Peek() {
			a.restartMicTest()
		}
	})
	ui.Watch(func() int { return a.langIdx.Get() }, func(_, _ int) { a.persist() })
	ui.Watch(func() bool { return a.swAutoPaste.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() bool { return a.swRestore.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() bool { return a.swSpace.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() bool { return a.swSilence.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() bool { return a.swStream.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() bool { return a.swRefine.Get() }, func(_, _ bool) { a.persist() })
	ui.Watch(func() string { return a.refineModel.Get() }, func(_, _ string) { a.persist() })
	ui.Watch(func() string { return a.refineGlossary.Get() }, func(_, _ string) { a.persist() })

	active := ui.Current().WindowActive()
	ui.Watch(func() bool { return active.Get() }, func(on, _ bool) {
		if on && a.settingsWin != nil {
			go a.refreshPermsAsync()
			a.authTick.Update(func(n int) int { return n + 1 })
		}
	})
	ui.Watch(func() int { return a.talkMode.Get() }, func(_, _ int) {
		if a.fnTracker != nil {
			a.fnTracker.reset()
		}
		a.persist()
		a.rebuildTrayMenu()
	})
	ui.Watch(func() bool { return a.swFnKey.Get() }, func(on, _ bool) {
		if !a.fnAvailable {
			return
		}
		a.releaseShortcut()
		a.applyShortcut()
		a.persist()
		if on && a.settingsWin != nil {
			go a.refreshPermsAsync()
		}
	})
	ui.Column().Style(setPageStyle).Children(func() {
		ui.Row().Style(s.PaddingX(20), s.PaddingY(14), s.Width(s.Fill)).Children(func() {
			ui.Segmented(a.page, "听写", "音频与账户", "最近转写").FillEqually().Label("设置分类").Style(s.Width(s.Fill))
		})
		ui.Divider()
		ui.DynamicOn(func() int { return a.page.Get() }, func(page int) {
			ui.ScrollView().Style(s.Grow(1), s.Width(s.Fill)).Children(func() {
				ui.Column().Style(setScrollBody).Children(func() {
					switch page {
					case 0:
						a.dictationSettings()
					case 1:
						a.audioSettings()
					case 2:
						a.historySettings()
					}
				})
			})
		})
	})
}

func (a *app) dictationSettings() {
	ui.DynamicOn(func() int { return a.authTick.Get() }, func(_ int) {
		info := readAuthDisplay()
		if info.State == authError {
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Text(info.Title).Style(setErrText)
				ui.Button("查看账户").OnClick(func() { a.page.Set(1) })
			})
		}
	})
	a.settingsSection("快捷键", func() {
		if a.releaseAvailable {
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Text("录音方式").Style(setRowTitle)
				ui.Segmented(a.talkMode, "按键开关", "按住说话").FillEqually().Label("录音方式").Style(s.Width(224))
			})
			ui.Divider()
		}
		if a.fnAvailable {
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Column().Style(s.Gap(4), s.Grow(1)).Children(func() {
					ui.Text("使用 fn 键").Style(setRowTitle)
					ui.Text(func() string {
						if !a.swFnKey.Get() {
							return "开启后使用键盘左下角 🌐 / fn 键触发"
						}
						if a.talkMode.Get() == 1 {
							return "按住 fn 录音，松开转写 · 按 Esc 取消"
						}
						return "连按两下 fn 录音，再连按两下转写 · 按 Esc 取消"
					}).Style(setRowSub)
				})
				ui.Switch(a.swFnKey, "").Label("使用 fn 键")
			})
		}
		ui.Show(func() bool { return a.usingFnGet() }, func() {
			ui.Text(func() string {
				if a.talkMode.Get() == 1 {
					return "按住 fn 超过 0.26 秒开始录音，单击仍可用于切换输入法。"
				}
				return "连按两下 fn 触发听写，单击 🌐 / fn 仍可用于切换输入法。"
			}).Style(setRowSub)
			ui.DynamicOn(func() int { return a.permTick.Get() }, func(_ int) {
				a.mu.Lock()
				allowed := a.permStatus[permissionflow.Accessibility].Status == permissionflow.Granted
				a.mu.Unlock()
				if !allowed {
					ui.Divider()
					a.accessibilityRow("fn", "允许 GPTVoice 在其他应用中响应 fn 键。", "如何允许监听 fn 键")
				}
			})
		}, func() {
			if a.fnAvailable {
				ui.Divider()
			}
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Column().Style(s.Gap(4), s.Grow(1)).Children(func() {
					ui.Text(func() string {
						if a.shortcut.Get().IsZero() {
							return "从菜单栏开始听写"
						}
						if a.talkMode.Get() == 1 {
							return "按住录音，松开转写"
						}
						return "按一下录音，再按一下转写"
					}).Style(setRowTitle)
					ui.Text("按 Esc 取消录音").Style(setRowSub)
				})
				rec := ui.ShortcutRecorder(a.shortcut).Label("听写快捷键").Placeholder("设置快捷键")
				rec.Style(s.MinWidth(150))
				rec.OnRecording(a.handleShortcutRecording)
			})
		})
		ui.Show(func() bool { return a.shortcutErr.Get() != "" }, func() { ui.Text(a.shortcutErr).Style(setErrText) })
		ui.Show(func() bool { return a.talkMode.Get() == 0 }, func() { ui.Divider(); a.switchRow("停顿 1.2 秒后自动转写", a.swSilence) })
	})
	ui.DynamicOn(func() int { return a.permTick.Get() }, func(_ int) {
		a.mu.Lock()
		allowed := a.permStatus[permissionflow.Microphone].Status == permissionflow.Granted
		a.mu.Unlock()
		if !allowed {
			ui.Column().Style(setCardStyle).Children(func() { a.permissionRow(permissionflow.Microphone) })
		}
	})
	a.settingsSection("文字输入", func() {
		a.switchRow("自动粘贴到光标处", a.swAutoPaste)
		ui.Show(func() bool { return a.swAutoPaste.Get() }, func() {
			ui.DynamicOn(func() int { return a.permTick.Get() }, func(_ int) {
				a.mu.Lock()
				allowed := a.permStatus[permissionflow.Accessibility].Status == permissionflow.Granted
				a.mu.Unlock()
				ui.Divider()
				if allowed {
					a.switchRow("粘贴后恢复原剪贴板", a.swRestore)
				} else {
					a.permissionRow(permissionflow.Accessibility)
				}
			})
		}, func() { ui.Text("转写后自动复制，按 ⌘V 粘贴。").Style(setRowSub) })
		ui.Divider()
		a.switchRow("文字末尾加空格", a.swSpace)
	})
	a.settingsSection("流式模式", func() {
		a.switchRowSub("边说边转写与实时预览", "说话间隙将已完成片段提前发往 ChatGPT 转写并实时预览（按 Esc 取消不会撤回已发片段），松开后更快出字。", a.swStream)
	})
	a.settingsSection("智能润色", func() {
		a.switchRowSub("轻量模型优化输出", "修正明显误识别、去除语气词与静音幻觉；失败时保留原文。", a.swRefine)
		ui.Show(func() bool { return a.swRefine.Get() }, func() {
			ui.Divider()
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
					ui.Text("润色模型").Style(setRowTitle)
					ui.Text("默认自动选用快速轻量模型以兼顾速度。").Style(setRowSub)
				})
				ui.SelectNamed(
					a.refineModel,
					func() []string {
						models := a.models.Get()
						opts := make([]string, 0, len(models)+1)
						opts = append(opts, "")
						for _, m := range models {
							opts = append(opts, m.Slug)
						}
						if cur := a.refineModel.Get(); cur != "" && !slices.Contains(opts, cur) {
							opts = append(opts, cur)
						}
						return opts
					},
					func(slug string) string {
						models := a.models.Get()
						if slug == "" {
							auto := pickAutoRefineModel(models)
							return "自动（" + auto.DisplayName + "）"
						}
						for _, m := range models {
							if m.Slug == slug {
								return m.DisplayName
							}
						}
						return slug
					},
				).Label("润色模型").Style(s.Width(224))
			})
			ui.Divider()
			ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
				ui.Column().Style(s.Gap(2)).Children(func() {
					ui.Text("常用词与专有名词").Style(setRowTitle)
					ui.Text("逗号分隔，帮助准确拼写产品名、人名或技术术语（可选）。").Style(setRowSub)
				})
				ui.TextInput(a.refineGlossary).
					Placeholder("例如：GPTVoice, MyGo, Codex, CoreGraphics").
					MaxLength(300).
					Label("常用词与专有名词").
					Style(s.Width(s.Fill))
			})
		})
	})

}

func (a *app) audioSettings() {

	ui.OnCleanup(a.stopMicTest)
	a.settingsSection("麦克风", func() {
		ui.Row().Style(setRowBetween).Children(func() {
			ui.SelectNamed(
				a.deviceID,
				func() []string {
					devs := a.devices.Get()
					opts := make([]string, 0, len(devs)+1)
					opts = append(opts, "")
					for _, d := range devs {
						opts = append(opts, d.ID)
					}
					return opts
				},
				func(id string) string {
					devs := a.devices.Get()
					if id == "" {
						for _, d := range devs {
							if d.IsDefault {
								return "系统默认（" + d.Name + "）"
							}
						}
						return "系统默认"
					}
					for _, d := range devs {
						if d.ID == id {
							return d.Name
						}
					}
					return "已断开的设备"
				},
			).Label("输入设备").Style(s.Grow(1))

			ui.Button("刷新").Key("refresh-devs").OnClick(func() {
				go a.loadDevices()
			})
		})

		ui.DynamicOn(func() int { return a.permTick.Get() }, func(_ int) { a.permissionRow(permissionflow.Microphone) })
		ui.Row().Style(setRowBetween).Children(func() {
			ui.Column().Style(s.Grow(1), s.Gap(4)).Children(func() {
				ui.Text("输入音量").Style(setRowSub)
				ui.ProgressBar(a.micLevel).Style(
					s.Width(s.Fill),
					s.Height(7),
					s.Radius(4),
					s.TextColor(s.Palette.Success),
				)
			})
			ui.Button(func() string {
				if a.micTesting.Get() {
					return "停止测试"
				}
				return "测试麦克风"
			}).Key("mic-test-btn").Disabled(func() bool {
				a.permTick.Get()
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.permStatus[permissionflow.Microphone].Status != permissionflow.Granted
			}).OnClick(func() {
				if a.micTesting.Peek() {
					a.stopMicTest()
				} else {
					a.startMicTest()
				}
			})
		})
	})
	a.settingsSection("转写服务", func() {
		ui.DynamicOn(func() int { return a.authTick.Get() }, func(_ int) {
			info := readAuthDisplay()
			dotCol := s.Palette.Success
			if info.State == authError {
				dotCol = s.Palette.Danger
			}
			ui.Row().Style(setRowBetween).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(8), s.Grow(1)).Children(func() {
					ui.Box().Style(s.Size(8, 8), s.Radius(4), s.NoShrink(true), s.Background(dotCol))
					ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
						ui.Text(info.Title).Style(setRowTitle)
						if info.Subtitle != "" {
							ui.Text(info.Subtitle).Style(setRowSub)
						}
					})
				})
				ui.Button("刷新").Key("refresh-auth").OnClick(func() {
					a.authTick.Update(func(n int) int { return n + 1 })
					go a.loadModels()
				})
			})
		})

		ui.Divider()

		ui.Row().Style(setRowBetween).Children(func() {
			ui.Text("识别语言").Style(setRowTitle)
			ui.Segmented(a.langIdx, "自动识别", "中文", "English").
				FillEqually().
				Label("识别语言").
				Style(s.Width(240))
		})

		ui.Row().Style(setRowBetween).Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
				ui.Text("测试连接").Style(setRowTitle)
				ui.Text("发送 1 秒静音，检查能否转写。").Style(setRowSub)
			})
			ui.Button(func() string {
				if a.testingTrans.Get() {
					return "测试中…"
				}
				return "测试转写"
			}).Key("test-transcribe").Disabled(a.testingTrans).OnClick(func() {
				if a.testingTrans.Peek() {
					return
				}
				a.testingTrans.Set(true)
				a.testText.Set("")
				a.testOK.Set(false)
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					_, err := testTranscribe(ctx)
					a.runOnMain(func() {
						a.testingTrans.Set(false)
						if err != nil {
							a.testOK.Set(false)
							a.testText.Set("测试失败：" + truncateRunes(err.Error(), 110))
						} else {
							a.testOK.Set(true)
							a.testText.Set("可以连接到 ChatGPT")
						}
					})
				}()
			})
		})

		ui.Show(func() bool { return a.testText.Get() != "" }, func() {
			ui.Text(a.testText).Style(
				s.FontSize(12),
				s.Dynamic(func() s.Attr {
					if a.testingTrans.Get() {
						return s.TextColor(s.Palette.TextMuted)
					}
					if a.testOK.Get() {
						return s.TextColor(s.Palette.Success)
					}
					return s.TextColor(s.Palette.Danger)
				}),
			)
		})
	})

}

func (a *app) historySettings() {
	confirm := ui.NewSignal(false)
	a.settingsSectionHeader("本机保留最近 20 条", func() {
		ui.Show(func() bool { return len(a.historySig.Get()) > 0 }, func() {
			ui.Show(func() bool { return confirm.Get() }, func() {
				ui.Row().Style(s.Gap(8)).Children(func() {
					ui.Button("取消").OnClick(func() { confirm.Set(false) })
					ui.Button("确认清空").Style(s.TextColor(s.Palette.Danger)).OnClick(func() { confirm.Set(false); a.clearHistory() })
				})
			}, func() { ui.Button("清空").Key("clear-hist").OnClick(func() { confirm.Set(true) }) })
		})
	}, func() {
		ui.Show(
			func() bool { return len(a.historySig.Get()) == 0 },
			func() {
				ui.Text("还没有听写记录").Style(setRowSub)
			},
			func() {
				ctx := ui.Current()
				ui.Column().Style(s.Width(s.Fill), s.Gap(4)).Children(func() {
					ui.For(a.historySig, func(e historyEntry) int64 { return e.ID }, func(e historyEntry) {
						entry := e
						ui.ButtonBase().Key(fmt.Sprintf("hist-%d", entry.ID)).Label("复制转写文本").Style(setHistItemStyle).OnClick(func() {
							mygo.Clipboard.WriteText(entry.Text)
							a.copiedID.Set(entry.ID)
							ctx.After(1400*time.Millisecond, func() {
								if a.copiedID.Peek() == entry.ID {
									a.copiedID.Set(0)
								}
							})
						}).Children(func() {
							ui.Column().Style(s.Grow(1), s.Gap(2)).Children(func() {
								ui.Text(strings.ReplaceAll(entry.Text, "\n", " ")).Style(
									s.FontSize(13),
									s.TextColor(s.Palette.Text),
									s.MaxLines(2),
								)
								if entry.At > 0 {
									ui.Text(formatHistoryTime(entry.At)).Style(setRowSub)
								}
							})
							ui.Text(func() string {
								if a.copiedID.Get() == entry.ID {
									return "已复制"
								}
								return "复制"
							}).Style(
								s.FontSize(12),
								s.NoShrink(true),
								s.Dynamic(func() s.Attr {
									if a.copiedID.Get() == entry.ID {
										return s.TextColor(s.Palette.Success)
									}
									return s.TextColor(s.Palette.TextMuted)
								}),
							)
						})
					})
				})
			},
		)
	})
}

func (a *app) settingsSection(title string, body func()) {
	a.settingsSectionHeader(title, nil, body)
}

func (a *app) settingsSectionHeader(title string, trailing func(), body func()) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(6)).Children(func() {
		ui.Row().Style(setRowBetween).Children(func() {
			ui.Text(title).Style(setSectionTitle)
			if trailing != nil {
				trailing()
			}
		})
		ui.Column().Style(setCardStyle).Children(body)
	})
}

func (a *app) switchRow(title string, sig *ui.Signal[bool]) {
	ui.Row().Style(setRowBetween).Children(func() { ui.Text(title).Style(setRowTitle); ui.Switch(sig, "").Label(title) })
}

func (a *app) switchRowSub(title, subtitle string, sig *ui.Signal[bool]) {
	ui.Row().Style(setRowBetween).Children(func() {
		ui.Column().Style(s.Gap(2), s.Grow(1)).Children(func() {
			ui.Text(title).Style(setRowTitle)
			ui.Text(subtitle).Style(setRowSub)
		})
		ui.Switch(sig, "").Label(title)
	})
}

// Live microphone level preview in Settings.
func (a *app) startMicTest() {
	a.mu.Lock()
	if a.busy {
		a.mu.Unlock()
		return
	}
	oldCancel := a.micTestCancel
	oldRec := a.micTestRec
	devID := a.set.DeviceID
	ctx, cancel := context.WithCancel(context.Background())
	a.micTestGen++
	myGen := a.micTestGen
	a.micTestCancel = cancel
	a.micTestRec = nil
	a.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
	}
	if oldRec != nil {
		oldRec.RequestStop()
	}

	a.micTesting.Set(true)
	a.micLevel.Set(0)

	go func() {
		defer func() {
			a.mu.Lock()
			same := a.micTestGen == myGen
			if same {
				a.micTestRec = nil
				a.micTestCancel = nil
			}
			a.mu.Unlock()
			if same {
				a.runOnMain(func() {
					a.mu.Lock()
					stillSame := a.micTestGen == myGen
					a.mu.Unlock()
					if stillSame {
						a.micTesting.Set(false)
						a.micLevel.Set(0)
					}
				})
			}
		}()

		rec, err := audiocapture.Open(audiocapture.Options{
			DeviceID: devID,
			Format:   audiocapture.PresetSpeech,
			HighPass: true,
		})
		if err != nil {
			return
		}
		a.mu.Lock()
		if a.micTestGen != myGen {
			a.mu.Unlock()
			_ = rec.Close()
			return
		}
		a.micTestRec = rec
		a.mu.Unlock()
		defer func() { _ = rec.Close() }()

		if err := rec.Start(); err != nil {
			return
		}
		buf := make([]float32, 640)
		lastUI := time.Now()
		for {
			if ctx.Err() != nil {
				return
			}
			_, err := rec.ReadFloat32(ctx, buf)
			if err != nil {
				return
			}
			if time.Since(lastUI) >= 40*time.Millisecond {
				lastUI = time.Now()
				lvl := rec.Level()
				// Map RMS perceptually into [0, 1]
				v := math.Sqrt(min(1.0, max(0.0, float64(lvl.RMS)*4.0)))
				a.runOnMain(func() {
					a.mu.Lock()
					stillSame := a.micTestGen == myGen
					a.mu.Unlock()
					if stillSame && a.micTesting.Peek() {
						a.micLevel.Set(v)
					}
				})
			}
		}
	}()
}

func (a *app) stopMicTest() {
	a.mu.Lock()
	cancel := a.micTestCancel
	rec := a.micTestRec
	a.micTestGen++
	stopGen := a.micTestGen
	a.micTestCancel = nil
	a.micTestRec = nil
	a.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if rec != nil {
		rec.RequestStop()
	}
	a.runOnMain(func() {
		a.mu.Lock()
		stillSame := a.micTestGen == stopGen
		a.mu.Unlock()
		if stillSame {
			a.micTesting.Set(false)
			a.micLevel.Set(0)
		}
	})
}

func (a *app) restartMicTest() {
	a.startMicTest()
}

type authDisplayState int

const (
	authOK authDisplayState = iota
	authError
)

type authDisplay struct {
	State    authDisplayState
	Title    string
	Subtitle string
}

func readAuthDisplay() authDisplay {
	auth, err := loadAuth()
	if err != nil {
		return authDisplay{
			State:    authError,
			Title:    "请先登录 ChatGPT",
			Subtitle: "在 Codex 中使用 ChatGPT 账户登录，再点刷新。",
		}
	}
	exp := tokenExpiry(auth.Tokens.AccessToken)
	if !exp.IsZero() && time.Now().After(exp) {
		return authDisplay{authError, "ChatGPT 登录已过期", "请在 Codex 中重新登录，再点刷新。"}
	}
	return authDisplay{authOK, "ChatGPT 已登录", "录音会发送到 ChatGPT 转写。"}
}

// testTranscribe sends 1s of silence as a connectivity check.
func testTranscribe(ctx context.Context) (string, error) {
	f, err := newRecording()
	if err != nil {
		return "", err
	}
	defer f.cleanup()
	ww, err := audiocapture.NewWAVWriter(f, audiocapture.PresetSpeech, audiocapture.WAVPCM16)
	if err != nil {
		return "", err
	}
	if err := ww.WriteFloat32(make([]float32, 16000)); err != nil {
		_ = ww.Close()
		return "", err
	}
	if err := ww.Close(); err != nil {
		return "", err
	}
	return transcribe(ctx, f.File, "", time.Second)
}

func (a *app) refreshPermsAsync() {
	check := func(p permissionflow.Permission) permState {
		st, err := permissionflow.Check(p)
		return permState{Status: st, Failed: err != nil}
	}
	mic := check(permissionflow.Microphone)
	acc := check(permissionflow.Accessibility)

	a.mu.Lock()
	prevAcc := a.permStatus[permissionflow.Accessibility]
	if a.permStatus[permissionflow.Microphone] == mic && prevAcc == acc {
		a.mu.Unlock()
		return
	}
	a.permStatus[permissionflow.Microphone] = mic
	a.permStatus[permissionflow.Accessibility] = acc
	a.mu.Unlock()

	accGrantedNow := prevAcc.Status != permissionflow.Granted && acc.Status == permissionflow.Granted
	a.runOnMain(func() {
		a.permTick.Update(func(n int) int { return n + 1 })
		if accGrantedNow && a.usingFnPeek() {
			a.applyShortcut()
		}
	})
}

func formatHistoryTime(unixSec int64) string {
	t := time.Unix(unixSec, 0)
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("01-02 15:04")
}
