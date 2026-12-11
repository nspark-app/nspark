package app

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// settingsSession 管理一次内置设置实例及跨窗重挂，不转移安装器的应用级所有权。
// 所有状态只在图线程访问；转移期间销毁旧正文不触发取消。
type settingsSession struct {
	options      settingsview.Options
	searchOwner  *core.Scope
	transferring bool
	ended        bool
	finish       func()
	detach       func()
	window       *desktop.Window
}

func newSettingsSession(cx *core.Scope, options settingsview.Options, finish func()) *settingsSession {
	s := &settingsSession{options: options, finish: finish}
	// 会话由响应式正文回调创建；显式切换到应用 owner，不让跨窗页面状态归属短命渲染。
	cx.Run(func() {
		if s.options.Section == nil {
			s.options.Section = core.NewSignal(cx, settingsview.SectionAppearance)
		}
		// 页面选择只是值状态；不创建在窗口清理时被重入销毁的应用级兄弟 owner。
		s.options.Page = settingsview.NewPageState(cx)
	})
	s.options.Back = &settingsview.BackHandler{}
	s.options.OnDispose = s.dispose
	return s
}

// bindTitleSearch 只把值快照带入新窗口，不把原生输入的 Holder 跨 Tree 放置。
// 新搜索归窗口的稳定子作用域，替换后旧实例及其监听立即失效。
func (s *settingsSession) bindTitleSearch(view *core.Scope) {
	var state titlesearch.State
	if previous := s.options.TitleSearch; previous != nil {
		state, _ = previous.Read()
		previous.Close()
	}
	if s.searchOwner != nil {
		s.searchOwner.Dispose()
	}
	view.Run(func() {
		s.searchOwner = view.Child()
		s.options.TitleSearch = titlesearch.New(s.searchOwner)
		_ = s.options.TitleSearch.Configure(state.Placeholder, state.Visible)
		_ = s.options.TitleSearch.SetText(state.Text)
	})
}

// dispose 幂等结束当前实例，跨窗重挂由新正文继续拥有取消责任。
func (s *settingsSession) dispose() {
	if s.transferring || s.ended {
		return
	}
	s.ended = true
	s.options.Back.Clear()
	if s.options.TitleSearch != nil {
		s.options.TitleSearch.Close()
	}
	if s.searchOwner != nil {
		s.searchOwner.Dispose()
		s.searchOwner = nil
	}
	if s.finish != nil {
		s.finish()
	}
}

// openDetachedSettings 重建同一内置设置页面，保留详情选择、分组与后台预览。
// owner 必须是应用作用域；OpenWindow 直接归属传入 Scope，不会自动提升到应用根。
// Holder、菜单、风险确认、焦点和滚动位置不跨 Tree 复用；不创建第三方运行会话。
func openDetachedSettings(owner *core.Scope, brand *core.SVG, session *settingsSession) {
	options := session.options
	// 内置设置只有一个实例；主入口传来的分组请求仍作用于该独立窗口。
	var window *desktop.Window
	// 回调在选择器答复时执行，窗口此时已创建；不唤起主面板的其它设置实例。
	options.Activate = func() {
		if session.ended || window == nil || window.Closed() {
			return
		}
		options.Section.Set(settingsview.SectionPlugins)
		window.Focus()
	}
	session.options = options
	end := func() {
		if window != nil {
			window.Close()
		}
	}
	window = desktop.OpenWindow(owner, desktop.WindowOptions{
		Title: settingsview.Title,
		Width: settingsview.Width, Height: settingsview.Height + launcher.DetachedHeaderHeight,
		Hidden: true, Material: initialWindowMaterial(owner),
		TitleBar: desktop.TitleBarHidden, TitleBarHeight: launcher.DetachedHeaderHeight,
		Constraints: desktop.WindowConstraints{MinWidth: 600, MinHeight: 360},
	}, func(view *core.Scope) core.Node {
		session.bindTitleSearch(view)
		options.TitleSearch = session.options.TitleSearch
		session.options = options
		bindWindowMaterial(view, nil)
		desktop.SetWindowControls(view, desktop.WindowControls{Style: desktop.WindowControlsSystem})
		// 分离后的正文可见性由自身窗口报告，不再跟随主面板的搜索模式。
		options.Visible = desktop.CurrentWindow(view).Visible
		view.Cleanup(session.dispose)
		view.OnKeyWith("ctrl+q", core.KeyOptions{When: core.KeyAlways}, end)
		view.OnBackPress(options.Back.Handle)
		pinned := core.NewSignal(view, false)
		options.Size = func() core.Size {
			size := view.Env().Window()
			return core.Size{
				Width:  size.Width,
				Height: max(1, size.Height-max(launcher.DetachedHeaderHeight, desktop.TitleBar(view).Top)),
			}
		}
		return core.View{
			TestID: "settings-detached", Style: core.Style{Direction: core.Column, FlexGrow: 1},
			StyleFunc: func() core.Style {
				background := core.RGB(0xFCFCFC)
				if view.Env().Dark() {
					background = core.RGB(0x202020)
				}
				return core.Style{Background: launcher.WindowSurfaceBackground(view, background)}
			},
			Children: []core.Node{
				launcher.DetachedHeaderForContent(view, &launcher.Content{
					DetachedTestID: "settings-detached-header", DetachedTitleTestID: "settings-detached-title",
					Title: "设置", Icon: brand,
					Center:          settingsview.TitleSearchNode(options.TitleSearch, session.searchOwner),
					DetachedActions: settingsPanelActions(brand, options, nil, end, nil, true),
					Pinned:          pinned,
				}),
				// 正文内部已响应主题、分组与快照；初始化不能订阅 KV 后重跑并误结束实例。
				core.Func(settingsview.Content(owner, options)),
			},
		}
	})
	session.window = window
	window.Focus()
}
