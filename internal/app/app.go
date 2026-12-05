// Package app 编排 NSpark 桌面宿主及其 NSGo 资源。
package app

import (
	"cmp"
	"context"
	_ "embed"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

const (
	appName = "NSpark"
	hotkey  = "alt+space"
)

//go:embed brand.svg
var brandSVG []byte

// Application 将搜索数据、启动操作和桌面资源纳入同一个应用作用域。
type Application struct {
	// settings 是无需扫描即可搜索的静态设置入口。
	settings []search.Entry
	// loadApplications 扫描开始菜单应用入口；允许返回部分结果和错误。
	loadApplications func(context.Context) ([]search.Entry, error)
	open             func(search.Entry) error
	log              *slog.Logger
}

// New 注入静态设置入口、开始菜单加载函数、启动操作和日志记录器。
func New(settings []search.Entry, loadApplications func(context.Context) ([]search.Entry, error), open func(search.Entry) error, log *slog.Logger) *Application {
	return &Application{
		// 复制调用方数据，避免发布后的快照被外部修改。
		settings:         cloneEntries(settings),
		loadApplications: loadApplications,
		open:             open,
		log:              log,
	}
}

// cloneEntries 复制条目切片及可变的 Keywords，确保快照不共享调用方数据。
func cloneEntries(entries []search.Entry) []search.Entry {
	cloned := slices.Clone(entries)
	for index := range cloned {
		cloned[index].Keywords = slices.Clone(cloned[index].Keywords)
	}
	return cloned
}

// Run 在主线程进入 NSGo 事件循环。退出时 NSGo 释放窗口、托盘及快捷键。
func (a *Application) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 目前不接收命令行文件，避免在安装流程接入前误处理 .nspark 路径。
	// 单实例标识由 cmd/nspark/nsgo.yaml 交给 NSGo 构建命令注入。
	nsgo.Run(func(cx *core.Scope) { a.start(ctx, cx) }, nsgo.LaunchFiles(nil))
	return ctx.Err()
}

func (a *Application) start(ctx context.Context, cx *core.Scope) {
	desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
	stop := context.AfterFunc(ctx, func() { cx.Post(cx.Quit) })
	cx.Cleanup(func() { stop() })

	// 先发布设置入口，让面板和托盘立即可用；开始菜单随后在后台补齐。
	entries := core.NewSignalFunc[[]search.Entry](cx, mergeEntries(a.settings, nil), nil)

	// 同一个品牌资源用于面板右上角与托盘，不依赖 exe 内的图标资源。
	brand := core.MustParseSVG(brandSVG)
	panel := openLauncherPanel(cx, func(view *core.Scope) core.Node {
		hide := desktop.CurrentWindow(view).Hide
		return launcher.View(view, launcher.Options{
			// 每次匹配读取当前不可变快照，异步发布后无需重建视图。
			Entries: entries.Get,
			Brand:   brand,
			Hide:    hide,
			Open: func(entry search.Entry) error {
				if err := a.open(entry); err != nil {
					return err
				}
				hide()
				return nil
			},
		})
	})
	// 关闭面板视为隐藏，保留托盘、快捷键和可复用的面板。
	panel.OnClosing(cx, func(e *desktop.WindowClosing) {
		e.Cancel()
		panel.Hide()
	})

	key := desktop.RegisterHotKey(cx, hotkey, panel.Toggle)
	desktop.NewTray(cx, desktop.TrayOptions{
		Title: appName, Tooltip: appName, OnClick: panel.Focus,
		View: func(*core.Scope) core.Node {
			return core.SVGView{SVG: brand, Class: "w-full h-full"}
		},
		Menu: func() []desktop.MenuItem {
			items := []desktop.MenuItem{{Label: "打开 NSpark", OnSelect: panel.Focus}}
			switch key.State() {
			case desktop.HotKeyTaken:
				items = append(items, desktop.MenuItem{Label: "Alt+Space 已被占用", Disabled: true})
			case desktop.HotKeyUnsupported:
				items = append(items, desktop.MenuItem{Label: "无法注册 Alt+Space", Disabled: true})
			}
			return append(items, desktop.MenuItem{Separator: true}, desktop.MenuItem{Label: "退出 NSpark", OnSelect: cx.Quit})
		},
	})
	desktop.OnReopen(cx, panel.Focus)
	// 面板与托盘就绪后再加载开始菜单，避免阻塞首次显示。
	a.loadApplicationsAsync(ctx, cx, entries)
	panel.Focus()
}

// openLauncherPanel 使用原生面板承载启动器，并由 NSGo 按内容调整尺寸。
func openLauncherPanel(cx *core.Scope, content func(*core.Scope) core.Node) *desktop.Window {
	return desktop.OpenPanel(cx, desktop.PanelOptions{
		Width: launcher.PanelWidth, Height: launcher.PanelMaxHeight,
		FitContent: true, Transparent: true, HideOnBlur: true,
	}, func(view *core.Scope) core.Node {
		keepLauncherPanelInWorkArea(view)
		return content(view)
	})
}

// keepLauncherPanelInWorkArea 在面板随内容增高越过屏幕工作区时上移窗口，
// 保持 NSGo 的内容尺寸和默认唤起位置不变。
func keepLauncherPanelInWorkArea(view *core.Scope) {
	view.Effect(func() {
		if !desktop.CurrentWindow(view).Visible() || !desktop.CanPlaceWindows(view) {
			return
		}

		frame := desktop.Frame(view)
		area := view.Env().Display().VisibleFrame
		// 需要平台报告有效位置、尺寸和显示器工作区才能判断越界。
		if !frame.Move || frame.Width <= 0 || frame.Height <= 0 ||
			area.Size.Width <= 0 || area.Size.Height <= 0 {
			return
		}

		placed := frame.Within(area)
		// 已在工作区内时保持原位，避免与默认唤起位置互相干扰。
		if placed.X == frame.X && placed.Y == frame.Y {
			return
		}
		// 只移动原点；尺寸留给 FitContent，避免覆盖 NSGo 刚按内容设置的宽高。
		desktop.SetWindowFrame(view, desktop.WindowFrame{X: placed.X, Y: placed.Y, Move: true})
	})
}

// loadApplicationsAsync 在唯一的后台 goroutine 中加载开始菜单，
// 并通过 cx.Post 在图线程发布设置与应用的新快照。
func (a *Application) loadApplicationsAsync(ctx context.Context, cx *core.Scope, entries *core.Signal[[]search.Entry]) {
	if a.loadApplications == nil {
		return
	}

	loadCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	cx.Cleanup(cancel)

	go func() {
		applications, err := a.loadApplications(loadCtx)
		cancel()
		// 宿主已退出时不再发布；cx.Post 也会在作用域销毁后跳过。
		if ctx.Err() != nil {
			return
		}

		cx.Post(func() {
			merged := mergeEntries(a.settings, applications)
			entries.Set(merged)
			// 来源错误可能含用户路径，日志只报告可用数量。
			if err != nil && a.log != nil {
				a.log.Warn("部分本地搜索入口无法读取", "applications", len(applications), "available", len(merged))
			}
		})
	}()
}

// mergeEntries 合并设置与应用入口，按 ID 去重并按标题、ID 稳定排序。
func mergeEntries(settings, applications []search.Entry) []search.Entry {
	merged := make([]search.Entry, 0, len(settings)+len(applications))
	seen := make(map[string]struct{}, len(settings)+len(applications))
	for _, group := range [][]search.Entry{settings, applications} {
		for _, entry := range group {
			if _, ok := seen[entry.ID]; ok {
				continue
			}
			seen[entry.ID] = struct{}{}
			// 复制 Keywords，避免发布后的快照与来源共享可变数据。
			entry.Keywords = slices.Clone(entry.Keywords)
			merged = append(merged, entry)
		}
	}

	slices.SortFunc(merged, func(a, b search.Entry) int {
		if c := cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return merged
}
