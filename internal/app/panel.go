package app

import (
	"time"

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
	recent *core.Signal[[]search.Entry],
) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		// Holder 暂离树不等于销毁；宿主模式让快捷键录入及时归还暂停责任。
		settings.Visible = func() bool {
			return mode.Get() == panelModeSettings && panel().Visible()
		}
		settings.Size = func() core.Size {
			size := launcher.ContentSizeWithinWorkArea(view, core.Size{
				Width: launcher.PanelWidth, Height: settingsview.Height + launcher.HeaderHeight,
			})
			size.Height = max(1, size.Height-launcher.HeaderHeight)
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
			// 更新入口可转移暂离正文槽的设置，此时插件仍占槽，不能切回启动器。
			if mode.GetUntracked() == panelModeSettings {
				showLauncher()
			}
			// 独立设置与原启动器是应用级兄弟；原窗口随后转为插件并关闭时不能级联销毁它。
			openDetachedSettings(panel().owner, brand, current)
			current.transferring = false
			current.detach = nil
		}
		content := func() *launcher.Content {
			if mode.Get() == panelModePlugin {
				if runner == nil {
					return nil
				}
				body := runner.Content()
				if current := panel(); body != nil && current != nil && current.detachedIcon != nil {
					body.IconURI = current.detachedIcon.Get
				}
				return body
			}
			if mode.Get() != panelModeSettings {
				return nil
			}
			if holder == nil {
				var current *settingsSession
				current = newSettingsSession(panel().owner, settings, func() {
					owner := panel()
					if owner == nil || owner.settings != current {
						return
					}
					owner.settings = nil
					// 旧窗口保留的 Holder 可以晚于新设置结束；只清自己的登记和预览责任。
					if owner.onSettingsChanged != nil && !owner.onSettingsChanged(current, nil) {
						return
					}
					if settings.Plugins.Cancel != nil {
						settings.Plugins.Cancel()
					}
				})
				session = current
				current.detach = detach
				panel().settings = current
				if panel().onSettingsChanged != nil {
					panel().onSettingsChanged(nil, current)
				}
				current.options.Activate = func() {
					if current.ended || view.Disposed() {
						return
					}
					current.options.Section.Set(settingsview.SectionPlugins)
					showSettings()
				}
				current.bindTitleSearch(view)
				holder = core.NewHolder(view, settingsview.Content(view, current.options))
			}
			var center core.Node
			if session.options.TitleSearch != nil {
				center = settingsview.TitleSearchNode(session.options.TitleSearch, session.searchOwner)
			}
			return &launcher.Content{
				Title: "设置", Body: holder.Place(), BackPress: session.options.Back.Handle,
				Back: showLauncher, End: end, Detach: detach, FocusBack: true,
				Center:  center,
				Actions: settingsPanelActions(brand, session.options, showLauncher, end, detach, false),
			}
		}
		// 卡片布局与窗口状态回调在渲染期才解析主面板：构造正文时外层尚未返回面板实例。
		cardLayout := func(bounds core.Bounds) { panel().cardLaidOut(bounds) }
		return a.launcherContent(index, brand, showSettings, content,
			func() bool { return mode.GetUntracked() == panelModeLauncher }, runner,
			cardLayout, panel, recent)(view)
	}
}

// settingsPanelActions 让右侧品牌与其左边的三点按钮操作同一个当前内容菜单。
// 分离只重挂内置设置，不表示第三方插件运行会话已接入。
func settingsPanelActions(
	brand *core.SVG,
	settings settingsview.Options,
	back, end, detach func(),
	independent bool,
) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		dark := cx.Env().Dark()
		text, background, border, hover := core.RGB(0x222222), core.RGB(0xFCFCFC), core.RGB(0xD6D6D6), core.RGB(0xEEEEEE)
		if dark {
			text, background, border, hover = core.RGB(0xF2F2F2), core.RGB(0x282828), core.RGB(0x484848), core.RGB(0x333333)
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
		style := core.Style{Height: core.Pt(34), Direction: core.Row, AlignItems: core.AlignCenter,
			CornerRadius: 4, FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: text}}
		var trigger core.Node = core.View{
			Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 8},
			Children: []core.Node{
				core.Text{TestID: "panel-content-more", Content: "⋮", Style: core.Style{Color: text, FontSize: 22}},
				core.SVGView{TestID: "panel-content-icon", SVG: brand,
					Style: core.Style{Width: core.Pt(34), Height: core.Pt(34)}},
			},
		}
		if independent {
			style = launcher.TitlebarToolStyle(cx)
			trigger = core.Icon{TestID: "panel-content-more", SVG: launcher.TitlebarMoreIcon,
				Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}
		}
		return core.View{
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			Children: []core.Node{base.Menu{
				TestID: "panel-content-actions", Label: "设置操作", Align: core.AlignEnd, Offset: 4,
				Style: style,
				PopupStyle: core.Style{Width: core.Pt(208), Background: background, BorderWidth: 1,
					BorderColor: border, CornerRadius: 6, Padding: core.All(4)},
				Trigger: trigger,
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

// 启动器失焦轮询与首次显示的宽限期。
// 原生窗口没有逐窗口失焦事件，使用有界轮询前台窗口句柄；宽限期避免窗口
// 尚未取得前台时被自己的第一次检查隐藏。
const (
	launcherFocusPoll  = 60 * time.Millisecond
	launcherFocusGrace = 750 * time.Millisecond
)

// openLauncherPanel 使用隐藏标题栏、不占任务栏的普通窗口承载启动器。
// Windows 始终使用满客户区布局与 DWM 圆角、阴影，避免整窗材质露在卡片留白中；
// 其它平台保留透明卡片。窗口形态不随材质变化，分离也不替换视图树。
func openLauncherPanel(cx *core.Scope, content func(*core.Scope) core.Node) *mainPanel {
	transparent := cx.Env().OS() != core.OSWindows
	width, height := launcher.PanelWidth, launcher.PanelMaxHeight
	if transparent {
		width, height = launcher.PanelOuterWidth, launcher.PanelOuterMaxHeight
	}
	panel := &mainPanel{owner: cx, detached: core.NewSignal(cx, false)}
	panel.Window = desktop.OpenWindow(cx, desktop.WindowOptions{
		Title: appName,
		Width: width, Height: height,
		Hidden: true, Transparent: transparent, NoShadow: transparent, SkipTaskbar: true,
		Material: initialWindowMaterial(cx),
		TitleBar: desktop.TitleBarHidden, PointerEvents: desktop.WindowPointerPainted,
		Constraints: desktop.WindowConstraints{NoResize: true, NoMinimize: true, NoMaximize: true},
	}, func(view *core.Scope) core.Node {
		panel.view = view
		panel.detachedIcon = core.NewSignal(view, "")
		panel.cardSize = core.NewSignal(view, core.Size{})
		bindWindowMaterial(view, func() bool { return transparent && !panel.detached.Get() })
		// 原生外框、DPI 或透明状态可先于/晚于卡片布局报告；独立绑定重试适配，
		// 不把环境变化放进正文 Dynamic，也不依赖卡片恰好发生第二次 OnLayout。
		view.Effect(func() {
			if panel.detached.Get() || view.Env().Minimized() || view.Env().Maximized() {
				return
			}
			panel.fit(panel.cardSize.Get())
		})
		// 隐藏标题栏保留零高度，正文自绘顶栏；系统控件全部隐藏。
		desktop.SetTitleBar(view, desktop.TitleBarHidden, 0)
		desktop.SetWindowControls(view, desktop.WindowControls{Hidden: true})
		desktop.SetWindowLevel(view, desktop.WindowLevelFloating)
		return content(view)
	})
	return panel
}

// mainPanel 集中管理启动器窗口的唤起、尺寸与失焦隐藏。
// 分离插件后同一窗口转换为独立插件窗口，随后由新的启动器窗口承接搜索。
type mainPanel struct {
	*desktop.Window
	// owner 是创建启动器的应用作用域，供可独立存活的内置设置使用；view 只拥有本窗正文。
	owner *core.Scope
	view  *core.Scope
	// cardSize 保存最近的实际卡片尺寸；只有启动器自动适配客户区。
	cardSize *core.Signal[core.Size]
	// fitConstraints 避免未改变的客户区约束反复刷新原生外框。
	fitConstraints desktop.WindowConstraints
	// settings 只登记唯一内置设置，分离后仍由同一主面板入口路由。
	settings *settingsSession
	// detached 表示窗口已从启动器原地转为独立正文窗口。
	detached *core.Signal[bool]
	// 独立标题栏与任务栏使用同一次读取，位图就绪只通知图标节点。
	detachedIcon *core.Signal[string]
	// onSettingsChanged 按旧实例身份更新宿主登记；拒绝旧实例清理时不取消当前预览。
	onSettingsChanged func(previous, next *settingsSession) bool
	// shown 表示窗口已显示过；此后内容变化保持用户已有位置。
	shown bool
	// focusStop 是当前前台轮询；只在图线程读写。
	focusStop func() bool
	// foreground 覆盖前台判断，仅测试使用；nil 时使用原生窗口句柄。
	foreground func() bool
	// keepVisibleOnBlur 在外部授权流程需要暂时切换到浏览器时维持面板。
	keepVisibleOnBlur func() bool
}

// Detached 返回窗口是否已转为独立正文窗口。
func (p *mainPanel) Detached() bool {
	return p != nil && p.detached != nil && p.detached.GetUntracked()
}

// cardLaidOut 接收视觉卡片尺寸供稳定 Effect 适配；透明卡片模式另加四周阴影留白。
// 独立窗口由用户调整尺寸，卡片铺满客户区，不回写窗口 Frame。
func (p *mainPanel) cardLaidOut(bounds core.Bounds) {
	if p == nil || p.view == nil || p.view.Disposed() || p.Detached() || bounds.Size.Height <= 0 {
		return
	}
	p.cardSize.Set(bounds.Size)
}

// detachChrome 把当前窗口原地转为独立窗口，不重建视图树或插件正文。
// 停止失焦轮询，恢复系统窗口按钮和普通层级，并打开任务栏入口与缩放。
func (p *mainPanel) detachChrome(title string) {
	if p == nil || p.view == nil || p.view.Disposed() || p.Detached() {
		return
	}
	p.stopFocusWatch()
	p.shown = true
	p.detached.Set(true)
	// 独立窗口统一使用原生外壳；兼容透明卡片路径，并恢复系统阴影与指针命中。
	desktop.SetWindowTransparent(p.view, false)
	desktop.SetWindowShadow(p.view, true)
	desktop.SetWindowPointerEvents(p.view, desktop.WindowPointerAuto)
	desktop.SetTitleBar(p.view, desktop.TitleBarHidden, launcher.DetachedHeaderHeight)
	desktop.SetWindowConstraints(p.view, desktop.WindowConstraints{MinWidth: 520, MinHeight: 360})
	desktop.SetWindowControls(p.view, desktop.WindowControls{Style: desktop.WindowControlsSystem})
	desktop.SetWindowLevel(p.view, desktop.WindowLevelNormal)
	desktop.SetSkipTaskbar(p.view, false)
	desktop.SetTitle(p.view, title)
}

// closeDetached 只关闭独立窗口，清理由窗口内容作用域负责；不创建或唤起搜索。
func (p *mainPanel) closeDetached() {
	if p == nil || !p.Detached() || p.Window == nil || p.Window.Closed() {
		return
	}
	p.Window.Close()
}

// fit 以卡片的实际宽高设置客户区；NSGo 的尺寸约束负责补足原生装饰。
// Frame 只负责外框位置：用实时测量的装饰范围保持居中/工作区，不硬编码边框。
// 约束与外框分步报告时会由稳定 Effect 重试；分离后不再调用。
func (p *mainPanel) fit(size core.Size) {
	if size.Width <= 0 || size.Height <= 0 {
		return
	}
	size = launcher.ContentSizeWithinWorkArea(p.view, size)
	insets := launcher.WindowInsets(p.view)
	if desktop.Transparent(p.view) {
		size.Width += 2 * launcher.PanelShadowInset
		size.Height += 2 * launcher.PanelShadowInset
	}
	constraints := desktop.WindowConstraints{
		MinWidth: size.Width, MaxWidth: size.Width, MinHeight: size.Height, MaxHeight: size.Height,
		NoResize: true, NoMinimize: true, NoMaximize: true,
	}
	if constraints != p.fitConstraints {
		p.fitConstraints = constraints
		desktop.SetWindowConstraints(p.view, constraints)
	}
	width, height := size.Width+insets.Width, size.Height+insets.Height
	area, frame := p.view.Env().Display().VisibleFrame, desktop.Frame(p.view)
	x, y := frame.X, frame.Y
	if !p.shown || !frame.Move || frame.Width <= 0 || frame.Height <= 0 {
		if area.Size.Width > 0 {
			x = area.Origin.X + (area.Size.Width-width)/2
		}
		if area.Size.Height > 0 {
			y = area.Origin.Y + (area.Size.Height-height)/2
		}
	}
	next := core.WindowFrame{X: x, Y: y, Width: width, Height: height, Move: true}
	if area.Size.Width > 0 && area.Size.Height > 0 {
		next = next.Within(area)
	}
	// 原生帧按设备像素取整，小于一个点的差异不再重复设置。
	if frame.Move && absPoints(frame.X, next.X) <= 1 && absPoints(frame.Y, next.Y) <= 1 &&
		absPoints(frame.Width, next.Width) <= 1 && absPoints(frame.Height, next.Height) <= 1 {
		return
	}
	desktop.SetWindowFrame(p.view, next)
}

// Focus 显示原窗口并开始前台轮询；不重建窗口或正文。
func (p *mainPanel) Focus() {
	if p == nil || p.Window == nil || p.Window.Closed() {
		return
	}
	p.shown = true
	p.Window.Focus()
	p.watchFocus()
}

// Toggle 与快捷键共用焦点路径，不调用会重新定位的原生 Toggle。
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

// Hide 隐藏窗口并停止前台轮询；窗口和正文保留给下次唤起。
func (p *mainPanel) Hide() {
	if p == nil {
		return
	}
	p.stopFocusWatch()
	if p.Window != nil && !p.Window.Closed() {
		p.Window.Hide()
	}
}

// watchFocus 轮询窗口是否仍是系统前台窗口，失焦后隐藏启动器。
// 宽限期内尚未取得前台不立即隐藏；一旦取得过后台，下一次前台切换即隐藏。
func (p *mainPanel) watchFocus() {
	p.stopFocusWatch()
	if p.view == nil || p.view.Disposed() || p.Detached() {
		return
	}
	foreground := p.foreground
	if foreground == nil {
		foreground = func() bool { return launcherForeground(p.view) }
	}
	deadline := p.view.Now().Add(launcherFocusGrace)
	wasFocused := false
	var check func()
	check = func() {
		if p.Window == nil || p.Window.Closed() || !p.Visible() || p.view.Disposed() {
			p.focusStop = nil
			return
		}
		isForeground := foreground()
		keepVisible := !isForeground && p.keepVisibleOnBlur != nil && p.keepVisibleOnBlur()
		if isForeground {
			wasFocused = true
		} else if !keepVisible && (wasFocused || !p.view.Now().Before(deadline)) {
			p.focusStop = nil
			p.Hide()
			return
		}
		p.focusStop = p.view.AfterFunc(launcherFocusPoll, check)
	}
	// Focus 可由设置按钮触发；首次计时器必须归属窗口，后续回调沿用同一 owner。
	p.view.Run(func() { p.focusStop = p.view.AfterFunc(launcherFocusPoll, check) })
}

// stopFocusWatch 取消尚未执行的前台轮询；没有轮询时不做任何事。
func (p *mainPanel) stopFocusWatch() {
	if p.focusStop != nil {
		p.focusStop()
		p.focusStop = nil
	}
}

// absPoints 返回两个布局点的绝对差，用于容忍原生像素取整。
func absPoints(a, b core.Points) core.Points {
	if a > b {
		return a - b
	}
	return b - a
}
