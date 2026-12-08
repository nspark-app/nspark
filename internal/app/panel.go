package app

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// panelContent 默认在启动器卡片内展示设置；只有明确分离才创建独立窗口。
// Holder 只在同一 Tree 内保留正文，分离由显式页面状态重挂实现。
func (a *Application) panelContent(
	index func() *search.Index,
	brand *core.SVG,
	mode *core.Signal[string],
	settings settingsview.Options,
	runner *pluginRunner,
	showSettings, showLauncher func(),
	panel func() *mainPanel,
) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		// Holder 暂离树不等于销毁；宿主模式让快捷键录入及时归还暂停责任。
		settings.Visible = func() bool {
			return mode.Get() == panelModeSettings && panel().Visible()
		}
		settings.Size = func() core.Size {
			size := core.Size{Width: launcher.PanelWidth, Height: settingsview.Height}
			area := view.Env().Display().VisibleFrame.Size
			if area.Width > 0 {
				size.Width = min(size.Width, max(110, area.Width-2*launcher.PanelShadowInset))
			}
			if area.Height > 0 {
				size.Height = min(size.Height, max(1, area.Height-2*launcher.PanelShadowInset-launcher.HeaderHeight))
			}
			return size
		}
		var holder *core.Holder
		var session *settingsSession
		end := func() {
			if holder != nil {
				holder.Dispose()
				holder = nil
				session = nil
			}
			showLauncher()
		}
		detach := func() {
			if holder == nil || session == nil || session.transferring {
				return
			}
			// 仅重挂内置设置的显式页面状态，不把 Holder 冒充跨 Tree 迁移。
			current := session
			current.transferring = true
			holder.Dispose()
			holder, session = nil, nil
			showLauncher()
			openDetachedSettings(view, brand, current)
			current.transferring = false
		}
		content := func() *launcher.Content {
			if mode.Get() == panelModePlugin {
				if runner == nil {
					return nil
				}
				return runner.Content()
			}
			if mode.Get() != panelModeSettings {
				return nil
			}
			if holder == nil {
				session = newSettingsSession(view, settings, func() {
					panel().settings = nil
					if settings.Plugins.Cancel != nil {
						settings.Plugins.Cancel()
					}
				})
				panel().settings = session
				current := session
				current.options.Activate = func() {
					if current.ended || view.Disposed() {
						return
					}
					current.options.Section.Set(settingsview.SectionPlugins)
					showSettings()
				}
				holder = core.NewHolder(view, settingsview.Content(view, current.options))
			}
			return &launcher.Content{
				Title: "设置", Body: holder.Place(), BackPress: session.options.Back.Handle,
				Back: showLauncher, End: end, Detach: detach, FocusBack: true,
				Actions: settingsPanelActions(brand, session.options, showLauncher, end, detach),
			}
		}
		return a.launcherContent(index, brand, showSettings, content,
			func() bool { return mode.GetUntracked() == panelModeLauncher }, runner)(view)
	}
}

// settingsPanelActions 让右侧品牌与其左边的三点按钮操作同一个当前内容菜单。
// 分离只重挂内置设置，不表示第三方插件运行会话已接入。
func settingsPanelActions(
	brand *core.SVG,
	settings settingsview.Options,
	back, end, detach func(),
) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		dark := cx.Env().Dark()
		text, background, border, hover := core.RGB(0x2D2A2A), core.RGB(0xF9F1F0), core.RGB(0xD8CAC7), core.RGB(0xF1E9E8)
		if dark {
			text, background, border, hover = core.RGB(0xF3EDEC), core.RGB(0x262120), core.RGB(0x4A403E), core.RGB(0x37302F)
		}
		itemStyle := core.Style{
			Height: core.Pt(32), Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Symmetric(0, 12), CornerRadius: 4, FontSize: 13, Color: text,
			Hover: &core.Style{Background: hover}, Focus: &core.Style{Background: hover},
		}
		chooseSection := func(value string) {
			if settings.Section != nil {
				settings.Section.Set(value)
			}
		}
		return core.View{
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			Children: []core.Node{base.Menu{
				TestID: "panel-content-actions", Label: "设置操作", Align: core.AlignEnd, Offset: 4,
				Style: core.Style{Height: core.Pt(34), Direction: core.Row, AlignItems: core.AlignCenter,
					CornerRadius: 4, FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: text}},
				PopupStyle: core.Style{Width: core.Pt(208), Background: background, BorderWidth: 1,
					BorderColor: border, CornerRadius: 6, Padding: core.All(4)},
				Trigger: core.View{
					Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 8},
					Children: []core.Node{
						core.Text{TestID: "panel-content-more", Content: "⋮",
							Style: core.Style{Color: text, FontSize: 22}},
						core.SVGView{TestID: "panel-content-icon", SVG: brand,
							Style: core.Style{Width: core.Pt(34), Height: core.Pt(34)}},
					},
				},
				Children: []core.Node{
					core.Show{When: func() bool { return detach != nil }, Then: func(*core.Scope) core.Node {
						return base.MenuItem{TestID: "panel-action-detach", Style: itemStyle, OnSelect: detach,
							Children: []core.Node{core.Text{Content: "分离窗口"},
								core.Text{Content: "Ctrl+D", Style: core.Style{Margin: core.Edges{Left: 16}, FontSize: 11}}}}
					}},
					base.MenuItem{TestID: "panel-action-general", Style: itemStyle,
						OnSelect: func() { chooseSection(settingsview.SectionGeneral) },
						Children: []core.Node{core.Text{Content: "通用设置"}}},
					base.MenuItem{TestID: "panel-action-appearance", Style: itemStyle,
						OnSelect: func() { chooseSection(settingsview.SectionAppearance) },
						Children: []core.Node{core.Text{Content: "外观设置"}}},
					base.MenuItem{TestID: "panel-action-plugins", Style: itemStyle,
						OnSelect: func() {
							chooseSection(settingsview.SectionPlugins)
							if settings.Plugins.Refresh != nil && settings.Plugins.State != nil {
								state := settings.Plugins.State()
								if !state.Busy() && state.Preview == nil && !state.RecoveryRequired {
									settings.Plugins.Refresh()
								}
							}
						},
						Children: []core.Node{core.Text{Content: "插件管理"}}},
					base.MenuSeparator{Style: core.Style{Height: core.Pt(1), Background: border, Margin: core.Symmetric(4, 0)}},
					core.Show{When: func() bool { return back != nil }, Then: func(*core.Scope) core.Node {
						return base.MenuItem{TestID: "panel-action-back", Style: itemStyle, OnSelect: back,
							Children: []core.Node{core.Text{Content: "返回搜索"}}}
					}},
					base.MenuItem{TestID: "panel-action-end", Style: itemStyle, OnSelect: end,
						Children: []core.Node{core.Text{Content: "结束运行"},
							core.Text{Content: "Ctrl+Q", Style: core.Style{Margin: core.Edges{Left: 16}, FontSize: 11}}}},
				},
			}},
		}
	})
}

// showPanelMode 在同一主面板内切换正文；已显示时不重复 Focus。
// NSGo 的原生 panel Focus 会重新定位，不能用它表示一次原地内容切换。
func showPanelMode(panel *mainPanel, mode *core.Signal[string], value string) {
	if value == panelModeSettings && panel != nil && panel.settings != nil {
		if window := panel.settings.window; window != nil && !window.Closed() {
			// 内置设置是单例：搜索、托盘和文件交付只聚焦已有独立窗。
			window.Focus()
			return
		}
	}
	mode.Set(value)
	if panel != nil && !panel.Visible() {
		panel.Focus()
	}
}

// openLauncherPanel 使用原生面板承载启动器及嵌入正文，尺寸由内容决定。
// 设置正文可以比搜索结果更高，但视觉宽度与四周透明阴影留白始终共用。
func openLauncherPanel(cx *core.Scope, content func(*core.Scope) core.Node) *mainPanel {
	panel := &mainPanel{}
	panel.Window = desktop.OpenPanel(cx, desktop.PanelOptions{
		Width: launcher.PanelOuterWidth,
		Height: max(launcher.PanelOuterMaxHeight,
			settingsview.Height+launcher.HeaderHeight+2*launcher.PanelShadowInset),
		FitContent: true, Transparent: true, HideOnBlur: true,
		PointerEvents: desktop.WindowPointerPainted,
	}, func(view *core.Scope) core.Node {
		panel.view = view
		keepLauncherPanelInWorkArea(view)
		panel.watchPosition()
		return content(view)
	})
	return panel
}

// mainPanel 集中管理所有唤起路径，记录原生最后位置；宽高仍由 FitContent 决定。
// 不保存跨进程坐标，不改 NSGo panel 的默认首次显示策略。
type mainPanel struct {
	*desktop.Window
	view *core.Scope
	last core.WindowFrame
	// anchored 首次显示沿用 NSGo 默认定位，只有恢复时才启用显式锚点。
	anchored bool
	// settings 只登记唯一内置设置，分离后仍由同一主面板入口路由。
	settings *settingsSession
}

// watchPosition 只记住可见面板的实际位置，并同步原生定位锚点。
// 拖动后 FitContent 也使用新锚点，不能再被上一次唤起的旧锚点拉回去。
func (p *mainPanel) watchPosition() {
	window := desktop.CurrentWindow(p.view)
	p.view.Effect(func() {
		if !window.Visible() || !desktop.CanPlaceWindows(p.view) {
			return
		}
		frame := desktop.Frame(p.view)
		if frame.Move && frame.Width > 0 && frame.Height > 0 && frame != p.last {
			p.last = frame
			if p.anchored {
				p.placeBeforeShow()
			}
		}
	})
}

// placeBeforeShow 使用 NSGo 0.5.0 公开的 MoveTo，让 OrderFront 在显示前完成定位。
// 该版本锚点间隙为 6 points；锚点从工作区顶边向下覆盖，避免增高时翻到锚点上方。
// 位置超出工作区时仍交由 NSGo 夹取，宽高继续由 FitContent 决定。
func (p *mainPanel) placeBeforeShow() {
	if p.view == nil || !p.last.Move {
		return
	}
	const anchorGap core.Points = 6
	area := p.view.Env().Display().VisibleFrame
	anchor := core.Bounds{
		Origin: core.Point{X: p.last.X, Y: area.Origin.Y - anchorGap},
		Size:   core.Size{Width: p.last.Width, Height: max(0, p.last.Y-area.Origin.Y)},
	}
	// 此 Window 始终是未 Dock 的 panel；MoveTo 只登记锚点，不显示隐藏窗口。
	_ = p.Window.MoveTo(anchor, core.PlaceBottom)
}

// Focus 先登记定位锚点，再显示原有窗口；不在可见后追加 SetWindowFrame 造成闪动。
func (p *mainPanel) Focus() {
	if p == nil || p.Window == nil || p.Window.Closed() {
		return
	}
	if p.last.Move {
		p.anchored = true
		p.placeBeforeShow()
	}
	p.Window.Focus()
}

// Toggle 与快捷键共用 Focus 的位置恢复，不直接调用会重新定位的原生 Toggle。
func (p *mainPanel) Toggle() {
	if p == nil || p.Window == nil || p.Window.Closed() {
		return
	}
	if p.Visible() {
		p.Hide()
		return
	}
	p.Focus()
}

// keepLauncherPanelInWorkArea 仅在随正文增高后超出工作区时移动原点。
// 宽高始终交给 FitContent；空间足够时不重新居中、不改变已有位置。
func keepLauncherPanelInWorkArea(view *core.Scope) {
	view.Effect(func() {
		if !desktop.CurrentWindow(view).Visible() || !desktop.CanPlaceWindows(view) {
			return
		}
		frame := desktop.Frame(view)
		area := view.Env().Display().VisibleFrame
		if !frame.Move || frame.Width <= 0 || frame.Height <= 0 || area.Size.Width <= 0 || area.Size.Height <= 0 {
			return
		}
		placed := frame.Within(area)
		if placed.X != frame.X || placed.Y != frame.Y {
			desktop.SetWindowFrame(view, desktop.WindowFrame{X: placed.X, Y: placed.Y, Move: true})
		}
	})
}
