package settings

import (
	"slices"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// pluginDetailState 只保存右侧详情的导航状态，不持有 Store 或独立安装记录。
// 每次绘制从最新展示快照取完整记录，动作仍提交用户当时看到的 expected。
type pluginDetailState struct {
	selectedID    *core.Signal[string]
	settingsOpen  *core.Signal[bool]
	uninstallOpen *core.Signal[bool]
	// deleteData 记录卸载确认框里“同时删除插件数据”的选择；关闭弹层即复位，
	// 避免上一次的选择泄漏到下一次卸载。
	deleteData *core.Signal[bool]
	// clearDataOpen 控制“清除插件数据”确认弹层，与卸载弹层相互独立。
	clearDataOpen *core.Signal[bool]
	// grantsRevision 在用户切换能力授权后触发授权卡片重绘；授权数据由宿主保存。
	grantsRevision *core.Signal[uint64]
}

func (s *pluginDetailState) open(id string) {
	s.settingsOpen.Set(false)
	s.uninstallOpen.Set(false)
	s.clearDataOpen.Set(false)
	s.deleteData.Set(false)
	s.selectedID.Set(id)
}

func (s *pluginDetailState) close() {
	s.settingsOpen.Set(false)
	s.uninstallOpen.Set(false)
	s.clearDataOpen.Set(false)
	s.deleteData.Set(false)
	s.selectedID.Set("")
}

// record 按当前选择取得最新快照副本；不存在时不凭旧记录重建插件。
func (s *pluginDetailState) record(state installflow.State) (catalog.Record, bool) {
	id := s.selectedID.Get()
	if id != "" {
		for _, record := range state.Records {
			if record.Manifest.ID == id {
				return record.Clone(), true
			}
		}
	}

	return catalog.Record{}, false
}

// pluginDetailVisible 仅覆盖列表和状态管理阶段，真正的安装预览仍使用原有流程。
func pluginDetailVisible(state installflow.State) bool {
	if state.Preview != nil {
		return false
	}
	switch state.Phase {
	case installflow.Idle, installflow.Complete, installflow.ChangingEnabled,
		installflow.Removing, installflow.Opening, installflow.Unavailable:
		return true
	default:
		return false
	}
}

func pluginEnabledLabel(enabled bool) string {
	if enabled {
		return "已启用"
	}

	return "已禁用"
}

// pluginSettingsDetailView 参考 ZTools 的右侧无遮罩详情：返回、标题、设置下拉及静态信息。
// 不另开窗口、不读取包内图标/正文；只提供已接线的启用状态与卸载动作。
func pluginSettingsDetailView(
	plugins InstallViewOptions,
	state installflow.State,
	colors settingsTheme,
	record catalog.Record,
	detail *pluginDetailState,
) core.Node {
	// 在正文实际挂载后登记返回处理；菜单和弹层先消费 Escape，再回到列表。
	return core.Dynamic(func(cx *core.Scope) core.Node {
		cx.OnBackPress(func() bool {
			detail.close()
			return true
		})
		return pluginDetailBody(plugins, state, colors, record, detail)
	})
}

// pluginDetailBody 保留详情正文和处理提示；仅确认后的快照才能改变状态与开关。
func pluginDetailBody(
	plugins InstallViewOptions,
	state installflow.State,
	colors settingsTheme,
	record catalog.Record,
	detail *pluginDetailState,
) core.Node {
	parts := make([]core.Node, 0, 4)
	if plugins.Notice != nil {
		if notice := plugins.Notice(); notice != "" {
			parts = append(parts, pluginSettingsNoticeView(colors, notice))
		}
	}
	if state.Message != "" {
		parts = append(parts, pluginSettingsStatusView(colors, state, state.Message))
	}
	if state.RecoveryRequired {
		parts = append(parts, pluginSettingsRecoveryView(colors))
	}

	name := pluginPreviewDisplayName(install.Preview{Manifest: record.Manifest})
	parts = append(parts, core.View{
		Style: core.Style{Direction: core.Column, Gap: 20, Padding: core.All(24)},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
				Children: []core.Node{
					pluginPreviewIcon(colors, install.Preview{Manifest: record.Manifest}),
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 6, FlexGrow: 1},
						Children: []core.Node{
							core.Text{TestID: "plugin-detail-name", Content: name,
								Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
							core.Text{TestID: "plugin-detail-status", Content: pluginEnabledLabel(record.Enabled),
								Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
				},
			},
			core.Text{TestID: "plugin-detail-description", Content: record.Manifest.Description,
				Style: core.Style{Color: colors.subtle, FontSize: 13}},
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 12},
				Children: []core.Node{
					pluginPreviewInfoRow(colors, "插件 ID", record.Manifest.ID, "plugin-detail-id"),
					pluginPreviewInfoRow(colors, "版本", record.Manifest.Version, "plugin-detail-version"),
					pluginPreviewInfoRow(colors, "发布者", pluginPublisherLabel(record.Source), "plugin-detail-publisher"),
					pluginPreviewInfoRow(colors, "来源", pluginPreviewSourceLabel(record.Source), "plugin-detail-source"),
					pluginPreviewInfoRow(colors, "声明能力", pluginPreviewCapabilitiesLabel(record.Manifest.Capabilities), "plugin-detail-capabilities"),
				},
			},
			core.Text{
				TestID:  "plugin-detail-runtime-note",
				Content: "启用仅开放搜索和运行入口；能力授权单独管理，变更在插件下次启动实例时生效。只应启用可信来源的插件。",
				Style:   core.Style{Color: colors.subtle, FontSize: 12},
			},
		},
	})

	parts = append(parts, pluginCapabilityGrantsCard(plugins, colors, record, detail, state))
	parts = append(parts, pluginUninstallDialog(colors, plugins, record, detail))
	parts = append(parts, pluginClearDataDialog(colors, plugins, record, detail))

	body := core.View{Style: core.Style{Direction: core.Column, Width: core.Pct(100), Gap: 12}, Children: parts}
	return detailFrame(colors, detailFrameOptions{
		TestID: "plugin-detail", Title: "插件详情", Back: detail.close,
		Actions: []core.Node{
			pluginDetailOpenButton(plugins, state, colors, record),
			pluginDetailClearDataButton(plugins, state, colors, detail),
			pluginDetailUninstallButton(plugins, state, colors, detail),
			pluginDetailSettings(plugins, state, colors, record, detail),
		}, Body: body,
	})
}

// pluginDetailActionsAllowed 只允许稳定快照上的记录动作；预览、忙碌或恢复时拒绝。
func pluginDetailActionsAllowed(state installflow.State) bool {
	stable := state.Phase == installflow.Idle || state.Phase == installflow.Complete
	return stable && !state.Busy() && state.Preview == nil && !state.RecoveryRequired
}

// pluginDetailOpenButton 参考 ZTools 的详情工具栏，在主面板内打开已启用插件。
// 禁用、忙碌、预览或恢复期间不建立运行会话，也不把打开动作伪装成可用。
func pluginDetailOpenButton(plugins InstallViewOptions, state installflow.State,
	colors settingsTheme, record catalog.Record,
) core.Node {
	allowed := plugins.Open != nil && record.Enabled && pluginDetailActionsAllowed(state)

	return base.Button{
		TestID:   "plugin-detail-open",
		Label:    "打开插件",
		Style:    pluginSettingsPrimaryButtonStyle(colors),
		Disabled: func() bool { return !allowed },
		OnPress: func(core.PressEvent) {
			if !allowed {
				return
			}
			// 只提交用户当前看到的完整记录；运行器会重新核对启用状态与固定版本。
			plugins.Open(record.Clone())
		},
		Children: []core.Node{core.Text{Content: "打开"}},
	}
}

// pluginDetailUninstallButton 参考 ZTools 的详情工具栏，用危险色文字打开二次确认。
func pluginDetailUninstallButton(plugins InstallViewOptions, state installflow.State,
	colors settingsTheme, detail *pluginDetailState,
) core.Node {
	allowed := plugins.Uninstall != nil && pluginDetailActionsAllowed(state)
	style := pluginSettingsSecondaryButtonStyle(colors)
	style.Color = colors.danger

	return base.Button{
		TestID:    "plugin-detail-uninstall",
		Label:     "卸载插件",
		Style:     style,
		StyleFunc: colors.controlStyle,
		Disabled:  func() bool { return !allowed },
		OnPress: func(core.PressEvent) {
			if !allowed {
				return
			}
			// 只打开确认弹层，不在这里提交卸载。
			detail.deleteData.Set(false)
			detail.uninstallOpen.Set(true)
		},
		Children: []core.Node{core.Text{Content: "卸载"}},
	}
}

// pluginUninstallDialog 是详情内的卸载二次确认。
//
// 不设置 OnConfirm：Return 不会默认卸载。只有危险确认按钮才提交记录；取消、
// 遮罩和 Esc 只关闭本弹层。插件数据默认保留，用户可勾选同时删除。
func pluginUninstallDialog(colors settingsTheme, plugins InstallViewOptions,
	record catalog.Record, detail *pluginDetailState,
) core.Node {
	name := pluginPreviewDisplayName(install.Preview{Manifest: record.Manifest})
	warning := "卸载会先结束该插件的运行，再移除已安装的插件文件，无法恢复。插件数据目录默认保留。"
	title := "确认卸载「" + name + "」"
	// 主动按钮关闭不会触发受控 Dialog 的 OnOpenChange，各条关闭路径必须显式复位。
	closeDialog := func() {
		detail.deleteData.Set(false)
		detail.uninstallOpen.Set(false)
	}

	return base.Dialog{
		Open: detail.uninstallOpen.Get,
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				closeDialog()
			}
		},
		TestID:                   "plugin-uninstall-dialog",
		BackdropTestID:           "plugin-uninstall-backdrop",
		Role:                     core.RoleAlertDialog,
		Label:                    "确认卸载本地插件",
		AccessibilityDescription: warning,
		BackdropStyle:            core.Style{Background: core.RGBA(0x000000, 0.32)},
		// 右侧内容从 200 points 处开始；左侧同宽占位让弹层在右侧视口居中。
		LayerStyle: core.Style{Direction: core.Row},
		Before: []core.Node{
			core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}},
		},
		PopupStyle: core.Style{
			Direction:    core.Column,
			Width:        core.Pct(100),
			MaxWidth:     core.Pt(pluginSettingsDialogWidth),
			Padding:      core.All(20),
			Gap:          14,
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{
				Content: title,
				Style:   core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold},
			},
			core.Text{
				Content: warning,
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			core.Text{
				Content: "插件数据默认保留，便于之后重新安装；只有勾选下方选项才会连同数据一起删除，且无法恢复。",
				Style:   core.Style{Color: colors.subtle, FontSize: 13},
			},
			base.Checkbox{
				TestID: "plugin-uninstall-delete-data", Label: "同时删除插件数据",
				Checked:  detail.deleteData.Get,
				OnChange: detail.deleteData.Set,
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8,
					FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
				IndicatorStyle: core.Style{
					Width: core.Pt(16), Height: core.Pt(16), FlexShrink: core.NoShrink,
					AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
					Background: colors.control, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 3,
				},
				Indicator: core.Text{TestID: "plugin-uninstall-delete-data-mark", ContentFunc: func() string {
					if detail.deleteData.Get() {
						return "✓"
					}
					return ""
				}, Style: core.Style{Color: colors.text, FontSize: 12}},
				Children: []core.Node{core.Text{
					Content: "同时删除插件数据（无法恢复）",
					Style:   core.Style{Color: colors.danger, FontSize: 13},
				}},
			},
			core.View{
				Style: core.Style{
					Direction:      core.Row,
					AlignItems:     core.AlignCenter,
					JustifyContent: core.JustifySpaceBetween,
					Gap:            12,
					Margin:         core.Edges{Top: 4},
				},
				Children: []core.Node{
					base.Button{
						TestID:    "plugin-uninstall-cancel",
						Style:     pluginSettingsSecondaryButtonStyle(colors),
						StyleFunc: colors.controlStyle,
						AutoFocus: true,
						OnPress: func(core.PressEvent) {
							closeDialog()
						},
						Children: []core.Node{core.Text{Content: "取消"}},
					},
					base.Button{
						TestID: "plugin-uninstall-confirm",
						Style:  pluginSettingsDangerButtonStyle(colors),
						OnPress: func(core.PressEvent) {
							// 真实确认按钮才关闭弹层并提交用户看到的完整记录与数据删除选择。
							deleteData := detail.deleteData.Get()
							closeDialog()
							if plugins.Uninstall != nil {
								plugins.Uninstall(record.Clone(), deleteData)
							}
						},
						Children: []core.Node{core.Text{Content: "确认卸载"}},
					},
				},
			},
		},
	}
}

// pluginDetailSettings 使用 Popover 承载真正的 Switch，保留 ZTools 的设置下拉层级。
// 原生菜单项不适合嵌入独立开关；仍由 NSGo 负责定位、焦点、外点及 Escape 关闭。
func pluginDetailSettings(
	plugins InstallViewOptions,
	state installflow.State,
	colors settingsTheme,
	record catalog.Record,
	detail *pluginDetailState,
) core.Node {
	allowed := plugins.SetEnabled != nil && pluginDetailActionsAllowed(state)
	track := core.Style{
		Width: core.Pt(34), Height: core.Pt(20), Padding: core.All(2), CornerRadius: 10,
		Direction: core.Row, AlignItems: core.AlignCenter, Background: colors.border,
	}
	if record.Enabled {
		track.Background = colors.text
		track.JustifyContent = core.JustifyEnd
	}

	return base.Popover{
		TestID: "plugin-detail-settings", Label: "插件设置",
		Open:         detail.settingsOpen.Get,
		OnOpenChange: func(open bool, _ base.Reason) { detail.settingsOpen.Set(open) },
		Style:        pluginSettingsSecondaryButtonStyle(colors), Align: core.AlignEnd, Offset: 4,
		StyleFunc:      colors.controlStyle,
		PopupStyleFunc: colors.popupStyle,
		PopupStyle: core.Style{
			Width: core.Pt(296), MaxWidth: core.Pct(100), Padding: core.All(14),
			Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		Trigger: core.Text{Content: "⚙", Style: core.Style{Color: colors.text, FontSize: 18}},
		Children: []core.Node{
			core.View{
				TestID: "plugin-detail-settings-popup",
				Style:  core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 4, FlexGrow: 1},
						Children: []core.Node{
							core.Text{Content: "启用插件", Style: core.Style{Color: colors.text, FontSize: 13}},
							core.Text{Content: "关闭后插件会从搜索和运行入口中隐藏",
								Style: core.Style{Color: colors.subtle, FontSize: 11}},
						},
					},
					base.Switch{
						TestID: "plugin-detail-enabled", Label: "启用插件",
						Checked:  func() bool { return record.Enabled },
						Disabled: func() bool { return !allowed },
						Style: core.Style{
							CornerRadius: 10,
							FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2},
							Disabled:     &core.Style{BorderWidth: 1, BorderColor: colors.border},
						},
						TrackStyle: track,
						TrackStyleFunc: func() core.Style {
							background := colors.border
							if current := colors.surfaceColors(); current.background == core.Transparent {
								// 关闭态轨道仍需和实色拇指区分，不能套用几乎同色的白色控件底。
								background = colors.border.Faded(0.85)
							}
							if record.Enabled {
								background = colors.text
							}
							if record.Enabled {
								return core.Style{Background: background, BorderColor: colors.text, JustifyContent: core.JustifyEnd}
							}
							return core.Style{Background: background, BorderColor: colors.border}
						},
						ThumbStyle: core.Style{
							Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8, Background: colors.card, Checked: &core.Style{Background: colors.card},
						},
						OnChange: func(enabled bool) {
							if !allowed {
								return
							}
							// 不乐观更改 Checked；只有后台确认后的记录才能改变状态。
							detail.settingsOpen.Set(false)
							plugins.SetEnabled(record.Clone(), enabled)
						},
					},
				},
			},
		},
	}
}

// pluginDetailClearDataButton 只在宿主提供清除动作时显示；危险操作先打开确认
// 弹层，不在标题栏里直接删除。
func pluginDetailClearDataButton(plugins InstallViewOptions, state installflow.State,
	colors settingsTheme, detail *pluginDetailState,
) core.Node {
	if plugins.ClearData == nil {
		return nil
	}
	allowed := pluginDetailActionsAllowed(state)
	style := pluginSettingsSecondaryButtonStyle(colors)
	style.Color = colors.danger

	return base.Button{
		TestID: "plugin-detail-clear-data", Label: "清除插件数据",
		Style: style, StyleFunc: colors.controlStyle,
		Disabled: func() bool { return !allowed },
		OnPress: func(core.PressEvent) {
			if allowed {
				detail.clearDataOpen.Set(true)
			}
		},
		Children: []core.Node{core.Text{Content: "清除数据"}},
	}
}

// pluginClearDataDialog 是只清除插件数据的二次确认；取消或 Esc 只关闭弹层，
// 不卸载插件也不改变启用状态。
func pluginClearDataDialog(colors settingsTheme, plugins InstallViewOptions,
	record catalog.Record, detail *pluginDetailState,
) core.Node {
	if plugins.ClearData == nil {
		return nil
	}
	name := pluginPreviewDisplayName(install.Preview{Manifest: record.Manifest})
	warning := "清除会删除该插件的持久化数据，无法恢复；插件文件与启用状态保持不变。"
	title := "确认清除「" + name + "」的插件数据"

	return base.Dialog{
		Open: detail.clearDataOpen.Get,
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				detail.clearDataOpen.Set(false)
			}
		},
		TestID:                   "plugin-clear-data-dialog",
		BackdropTestID:           "plugin-clear-data-backdrop",
		Role:                     core.RoleAlertDialog,
		Label:                    "确认清除插件数据",
		AccessibilityDescription: warning,
		BackdropStyle:            core.Style{Background: core.RGBA(0x000000, 0.32)},
		LayerStyle:               core.Style{Direction: core.Row},
		Before: []core.Node{
			core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}},
		},
		PopupStyle: core.Style{
			Direction:    core.Column,
			Width:        core.Pct(100),
			MaxWidth:     core.Pt(pluginSettingsDialogWidth),
			Padding:      core.All(20),
			Gap:          14,
			Background:   colors.card,
			BorderWidth:  1,
			BorderColor:  colors.border,
			CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{Content: title,
				Style: core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: warning, Style: core.Style{Color: colors.subtle, FontSize: 13}},
			core.View{
				Style: core.Style{
					Direction: core.Row, AlignItems: core.AlignCenter,
					JustifyContent: core.JustifySpaceBetween, Gap: 12, Margin: core.Edges{Top: 4},
				},
				Children: []core.Node{
					base.Button{
						TestID: "plugin-clear-data-cancel",
						Style:  pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
						AutoFocus: true,
						OnPress:   func(core.PressEvent) { detail.clearDataOpen.Set(false) },
						Children:  []core.Node{core.Text{Content: "取消"}},
					},
					base.Button{
						TestID: "plugin-clear-data-confirm", Style: pluginSettingsDangerButtonStyle(colors),
						OnPress: func(core.PressEvent) {
							detail.clearDataOpen.Set(false)
							if plugins.ClearData != nil {
								plugins.ClearData(record.Clone())
							}
						},
						Children: []core.Node{core.Text{Content: "确认清除"}},
					},
				},
			},
		},
	}
}

// pluginCapabilityGrantsCard 列出声明能力并允许逐项撤销或重新授权。
//
// 授权名单由宿主持久化；本卡片只提交用户动作，并明确变更在下次启动实例时
// 生效，不声称能立即收回运行中实例已取得的权限。
func pluginCapabilityGrantsCard(plugins InstallViewOptions, colors settingsTheme,
	record catalog.Record, detail *pluginDetailState, state installflow.State,
) core.Node {
	declared := uniqueCapabilities(record.Manifest.Capabilities)
	if len(declared) == 0 {
		return nil
	}
	setGrant := plugins.SetCapabilityGrant
	allowed := setGrant != nil && pluginDetailActionsAllowed(state)

	return core.Dynamic(func(*core.Scope) core.Node {
		detail.grantsRevision.Get()
		permissions := PluginPermissions{}
		if plugins.CapabilityGrants != nil {
			permissions = plugins.CapabilityGrants(record)
		}
		rows := make([]core.Node, 0, len(declared)+1)
		if notice := pluginCapabilityNotice(declared); notice != "" {
			rows = append(rows, core.Text{TestID: "plugin-detail-capability-notice", Content: notice,
				Style: core.Style{Color: colors.subtle, FontSize: 11}})
		}
		for _, capability := range declared {
			capability := capability
			checked := slices.Contains(permissions.Granted, capability)
			label := pluginCapabilityLabel(capability)
			status := "已撤销"
			if plugins.CapabilityGrants == nil {
				status = "授权状态不可用"
			} else if checked {
				status = "已授权"
			} else if slices.Contains(permissions.Pending, capability) {
				status = "首次使用时确认"
			}
			if slices.Contains(permissions.RestartRequired, capability) {
				status += " · 重启插件后生效"
			}
			rows = append(rows, core.View{
				TestID: "plugin-capability-row-" + capability,
				Style:  core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12},
				Children: []core.Node{
					core.View{Style: core.Style{Direction: core.Column, Gap: 3, FlexGrow: 1}, Children: []core.Node{
						core.Text{Content: label, Style: core.Style{Color: colors.text, FontSize: 13}},
						core.Text{TestID: "plugin-capability-status-" + capability, Content: status,
							Style: core.Style{Color: colors.subtle, FontSize: 11}},
					}},
					base.Switch{
						TestID: "plugin-capability-" + capability, Label: "授予能力 " + label,
						Checked:  func() bool { return checked },
						Disabled: func() bool { return !allowed },
						Style: core.Style{FocusVisible: &core.Style{
							OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
						TrackStyle: core.Style{
							Width: core.Pt(34), Height: core.Pt(20), Direction: core.Row,
							AlignItems: core.AlignCenter, Padding: core.All(2), CornerRadius: 10,
							Background: colors.control, BorderWidth: 1, BorderColor: colors.border,
							Checked: &core.Style{Background: colors.text, BorderColor: colors.text,
								JustifyContent: core.JustifyEnd},
						},
						TrackStyleFunc: func() core.Style {
							current := colors.surfaceColors()
							if checked {
								return core.Style{Background: colors.text, BorderColor: colors.text,
									JustifyContent: core.JustifyEnd}
							}
							return core.Style{Background: current.control, BorderColor: current.border}
						},
						ThumbStyle: core.Style{
							Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8,
							Background: colors.subtle,
							Checked:    &core.Style{Background: colors.card},
						},
						OnChange: func(next bool) {
							if !allowed || next == checked {
								return
							}
							setGrant(record.Clone(), capability, next)
							detail.grantsRevision.Update(func(value uint64) uint64 { return value + 1 })
						},
					},
				},
			})
		}

		return core.View{
			TestID:    "plugin-detail-grants",
			Role:      core.RoleGroup,
			StyleFunc: colors.cardStyle,
			Style: core.Style{
				Direction: core.Column, Gap: 10, Padding: core.All(16),
				Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
			},
			Children: append([]core.Node{
				core.Text{Content: "能力授权", Style: core.Style{Color: colors.text, FontSize: 14, FontWeight: core.FontWeightSemibold}},
				core.Text{Content: "授权变更将在重启插件后生效。请关闭该插件的所有运行实例再重新打开。",
					Style: core.Style{Color: colors.subtle, FontSize: 11}},
			}, rows...),
		}
	})
}
