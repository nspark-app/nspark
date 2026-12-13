// Package preview 为本地插件项目提供独立原生开发窗与热预览。
//
// 预览只编译并运行开发者本机的 TSX 源码，不安装、不写正式安装目录、不改
// 版本，也不授予任何能力。它用于开发期界面迭代，不替代 NSpark 的安装、
// 授权和正式运行链路，也不是 OS 沙箱。
package preview

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"path/filepath"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/tsx"
	// 与正式插件运行时一致，注册 Button、Input、Switch 等 nsgo/ui 组件。
	_ "github.com/nsgo-dev/nsgo/tsx/ui"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	_ "github.com/nspark-dev/nspark/internal/plugin/tsxicons"
	"github.com/nspark-dev/nspark/internal/plugin/tsxtypes"
)

const (
	// DefaultWidth 与 DefaultHeight 是独立预览窗的默认内容尺寸。
	DefaultWidth  core.Points = 860
	DefaultHeight core.Points = 640

	// initialCompileTimeout 限制首次编译；编译器没有 context 参数，超时只能在
	// 编译前后生效。
	initialCompileTimeout = 2 * time.Minute

	// statusLimit 限制标题栏状态文本，完整错误写入 stderr。
	statusLimit = 96
)

// Options 是一次本地热预览的显式输入。
type Options struct {
	Directory string
	Source    string
	// Development 接受已支持的能力声明，但不授予能力。EntryCode 只选择普通文本界面入口。
	Development bool
	EntryCode   string
	Width       core.Points
	Height      core.Points
	// Theme 为空时跟随系统；可用 system、light、dark。
	Theme string
	// Material 为空时 Windows 使用云母、其他平台无材质；可用 none、mica、
	// acrylic、tabbed。
	Material string
	// Logger 接收编译失败和监听错误；nil 使用标准 logger。
	Logger *log.Logger
}

// Run 编译项目并打开独立预览窗，直到窗口关闭或 ctx 取消。
func Run(ctx context.Context, options Options) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if options.Width <= 0 {
		options.Width = DefaultWidth
	}
	if options.Height <= 0 {
		options.Height = DefaultHeight
	}
	theme, err := resolveTheme(options.Theme)
	if err != nil {
		return err
	}
	material, err := resolveMaterial(options.Material)
	if err != nil {
		return err
	}
	options.Theme = theme.value
	options.Material = material.value
	logger := options.Logger
	if logger == nil {
		logger = log.Default()
	}
	// 类型声明生成失败不阻塞预览，但要让开发者知道编辑器提示可能未更新。
	if _, err := tsxtypes.Sync(options.Directory); err != nil {
		logger.Printf("类型声明生成失败: %v", err)
	}

	compile := project.CompileHot
	if options.Development {
		compile = project.CompileDevelopment
	}
	compileCtx, cancel := context.WithTimeout(ctx, initialCompileTimeout)
	compiled, err := compile(compileCtx, options.Directory, options.Source)
	cancel()
	if err != nil {
		return err
	}

	entry, err := developmentEntry(compiled.Manifest, options.EntryCode)
	if err != nil {
		return err
	}
	return runWindow(ctx, options, theme.appearance, material.material, compiled, entry, compile, logger)
}

func developmentEntry(plugin manifest.Manifest, code string) (manifest.Entry, error) {
	if code == "" {
		return manifest.Entry{}, nil
	}
	for _, entry := range plugin.Entries {
		if entry.Code == code {
			if entry.Mode == manifest.EntryModeNone || entry.MainPush || (entry.Type != "" && entry.Type != "text") ||
				plugin.IsDataMigrationEntry(code) {
				return manifest.Entry{}, errors.New("开发窗口只支持普通文本界面入口")
			}
			return entry, nil
		}
	}
	return manifest.Entry{}, fmt.Errorf("清单中没有入口 %q", code)
}

// 启动时绑定的只读入口与窗口同寿命，热更新不能让新正文读到过期参数。
func checkReload(pluginID string, entry manifest.Entry, next manifest.Manifest) error {
	updated, err := developmentEntry(next, entry.Code)
	if err != nil {
		return err
	}
	if next.ID != pluginID || !maps.Equal(entry.Params, updated.Params) {
		return errors.New("插件 ID 或入口参数已改变，请重新启动开发窗口")
	}
	return nil
}

// runWindow 在 NSGo 事件循环中打开窗口，并把文件变化热更新到同一运行实例。
func runWindow(
	ctx context.Context,
	options Options,
	appearance core.Appearance,
	material desktop.WindowMaterial,
	compiled project.Compiled,
	entry manifest.Entry,
	compile compileProjectFunc,
	logger *log.Logger,
) error {
	pluginApp, update := tsx.Hot(compiled.Source, compiled.Bundle)
	instanceDir := options.Directory
	if absolute, err := filepath.Abs(options.Directory); err == nil {
		instanceDir = absolute
	}
	instanceKey := "nspark-dev-preview:" + filepath.Clean(instanceDir)
	if options.Development {
		instanceKey = "nspark-dev-run:" + entry.Code + ":" + filepath.Clean(instanceDir)
	}

	nsgo.Run(func(cx *core.Scope) {
		desktop.SetShutdownMode(cx, desktop.ShutdownOnLastWindowClose)
		cx.SetAppearance(appearance)

		initialStatus := "已加载，保存源文件后自动更新"
		if options.Development {
			initialStatus = "开发模式 · 未授权插件能力"
			if entry.Code != "" {
				initialStatus += " · " + entry.Code
			}
		}
		status := core.NewSignal(cx, initialStatus)
		healthy := core.NewSignal(cx, true)
		identity := core.NewSignal(cx, previewIdentity(compiled.Manifest))
		theme := core.NewSignal(cx, options.Theme)
		windowMaterial := core.NewSignal(cx, options.Material)

		runCtx, stop := context.WithCancel(ctx)
		cx.Cleanup(stop)
		cancelQuit := context.AfterFunc(ctx, func() { cx.Post(cx.Quit) })
		cx.Cleanup(func() { cancelQuit() })

		var windowScope *core.Scope
		var windowContent core.Node
		setTheme := func(value string) {
			choice, err := resolveTheme(value)
			if err != nil {
				return
			}
			cx.SetAppearance(choice.appearance)
			theme.Set(choice.value)
		}
		setMaterial := func(value string) {
			choice, err := resolveMaterial(value)
			if err != nil {
				return
			}
			if windowScope != nil && !windowScope.Disposed() {
				desktop.SetWindowMaterial(windowScope, choice.material)
			}
			windowMaterial.Set(choice.value)
		}
		content := func(window *core.Scope) core.Node {
			windowScope = window
			var mountErr error
			window.Run(func() {
				windowContent, mountErr = pluginruntime.MountDevelopmentWindow(
					window,
					"搜索预览内容…",
					entry,
					pluginApp,
					func(titleSearch, body core.Node) core.Node {
						return previewRootWithTitleSearch(
							window, identity, theme, windowMaterial,
							setTheme, setMaterial,
							func(*core.Scope) core.Node { return body },
							status, healthy, titleSearch, options.Development,
						)
					},
				)
			})
			if mountErr != nil {
				panic(mountErr)
			}
			// Windows 只有在带材质的窗口上才能运行期切换材质；先应用所选值，
			// 即使它是 None，合成通道也已由 WindowOptions.Material 建立。
			desktop.SetWindowMaterial(window, material)
			return windowContent
		}
		windowKey := "nspark-dev-preview"
		if options.Development {
			windowKey = "nspark-dev-run"
		}
		if window := desktop.OpenWindow(cx, desktop.WindowOptions{
			Title:          previewTitle(compiled.Manifest, options.Development),
			Width:          options.Width,
			Height:         options.Height,
			Key:            windowKey,
			Material:       bootstrapMaterial(material),
			TitleBar:       desktop.TitleBarHidden,
			TitleBarHeight: 38,
		}, content); window == nil {
			// 非桌面目标没有独立窗口时退回主视图，仍保留同一热更新会话。
			nsgo.SetMainView(cx, content)
		}

		go func() {
			err := watch(
				runCtx,
				options.Directory,
				compiled.Source,
				func(ctx context.Context, directory, source string) (project.Compiled, error) {
					next, err := compile(ctx, directory, source)
					if err == nil && options.Development {
						err = checkReload(compiled.Manifest.ID, entry, next.Manifest)
					}
					return next, err
				},
				func(next project.Compiled) {
					cx.Post(func() {
						update(next.Bundle)
						identity.Set(previewIdentity(next.Manifest))
						if windowScope != nil && !windowScope.Disposed() {
							desktop.SetTitle(windowScope, previewTitle(next.Manifest, options.Development))
						}
						status.Set("已更新 " + time.Now().Format("15:04:05"))
						healthy.Set(true)
					})
				},
				func(err error) {
					logger.Printf("编译失败: %v", err)
					cx.Post(func() {
						status.Set("编译失败: " + shortError(err))
						healthy.Set(false)
					})
				},
				previewPollInterval,
			)
			if err != nil && !errors.Is(err, context.Canceled) {
				logger.Printf("监听停止: %v", err)
				cx.Post(func() {
					status.Set("监听停止: " + shortError(err))
					healthy.Set(false)
				})
			}
		}()
	}, nsgo.InstanceKey(instanceKey), nsgo.WindowSize(options.Width, options.Height), nsgo.LaunchFiles(nil))

	if err := ctx.Err(); err != nil && !errors.Is(err, context.Canceled) {
		return err
	}

	return nil
}

// previewRoot 保留不带标题栏搜索的预览壳，用于既有界面测试和调用点。
func previewRoot(
	cx *core.Scope,
	identity *core.Signal[string],
	theme, material *core.Signal[string],
	setTheme, setMaterial func(string),
	app func(*core.Scope) core.Node,
	status *core.Signal[string],
	healthy *core.Signal[bool],
) core.Node {
	return previewRootWithTitleSearch(
		cx, identity, theme, material, setTheme, setMaterial,
		app, status, healthy, nil, false,
	)
}

// previewRootWithTitleSearch 把插件正文和可选的标题栏搜索放进预览壳。
func previewRootWithTitleSearch(
	cx *core.Scope,
	identity *core.Signal[string],
	theme, material *core.Signal[string],
	setTheme, setMaterial func(string),
	app func(*core.Scope) core.Node,
	status *core.Signal[string],
	healthy *core.Signal[bool],
	titleSearch core.Node,
	development bool,
) core.Node {
	return core.View{
		TestID:  "preview-root",
		Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		StyleFunc: func() core.Style {
			return core.Style{
				Width: core.Pct(100), Height: core.Pct(100), Direction: core.Column,
				Background: previewSurfaceBackground(cx),
			}
		},
		Children: []core.Node{
			previewHeader(cx, identity, theme, material, setTheme, setMaterial, status, healthy, development),
			core.Show{When: func() bool { return titleSearch != nil }, Then: func(*core.Scope) core.Node {
				return core.View{
					TestID: "preview-titlebar-search",
					Style: core.Style{
						Direction: core.Row, AlignItems: core.AlignCenter,
						Padding: core.Symmetric(2, 12), MinWidth: core.Pt(0), Height: core.Pt(34),
					},
					Children: []core.Node{titleSearch},
				}
			}},
			core.View{
				TestID: "preview-body",
				Style:  core.Style{FlexGrow: 1, Direction: core.Column},
				Children: []core.Node{
					app(cx),
				},
			},
		},
	}
}

// previewHeader 显示插件身份、主题/材质控制和最近一次编译状态。
func previewHeader(
	cx *core.Scope,
	identity *core.Signal[string],
	theme, material *core.Signal[string],
	setTheme, setMaterial func(string),
	status *core.Signal[string],
	healthy *core.Signal[bool],
	development bool,
) core.Node {
	return core.View{
		TestID: "preview-header",
		StyleFunc: func() core.Style {
			palette := cx.Palette()
			return core.Style{
				Direction: core.Column, Gap: 6, Padding: core.Symmetric(6, 12),
				Background: previewHeaderBackground(cx), BorderColor: palette.Border,
				Borders: core.Edges{Bottom: 1},
			}
		},
		Children: []core.Node{
			previewIdentityRow(cx, identity, status, healthy, development),
			previewControls(cx, theme, material, setTheme, setMaterial),
		},
	}
}

// previewIdentityRow 显示开发预览标记、插件身份和编译状态。
func previewIdentityRow(
	cx *core.Scope,
	identity *core.Signal[string],
	status *core.Signal[string],
	healthy *core.Signal[bool],
	development bool,
) core.Node {
	badge := "开发预览"
	if development {
		badge = "本地开发 · 未授权能力"
	}
	return core.View{
		TestID: "preview-identity-row",
		Style:  core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10},
		Children: []core.Node{
			core.Text{
				TestID: "preview-badge", Content: badge, MaxLines: 1,
				StyleFunc: func() core.Style {
					palette := cx.Palette()
					return core.Style{
						FontSize: 11, FontWeight: core.FontWeightSemibold,
						Color: palette.AccentText, Background: palette.Accent,
						Padding: core.Symmetric(2, 8), CornerRadius: 4, FlexShrink: core.NoShrink,
					}
				},
			},
			core.Text{
				TestID: "preview-identity", ContentFunc: identity.Get, MaxLines: 1,
				StyleFunc: func() core.Style {
					return core.Style{FontSize: 12, Color: cx.Palette().Text, FlexShrink: core.Shrink(1)}
				},
			},
			core.View{Style: core.Style{FlexGrow: 1}},
			core.Text{
				TestID: "preview-status", ContentFunc: status.Get, MaxLines: 1,
				StyleFunc: func() core.Style {
					palette := cx.Palette()
					color := palette.Success
					if !healthy.Get() {
						color = palette.Danger
					}
					return core.Style{FontSize: 12, Color: color, FlexShrink: core.Shrink(1)}
				},
			},
		},
	}
}

// previewControls 提供主题和窗口材质切换；两者都只影响当前预览会话。
func previewControls(
	cx *core.Scope,
	theme, material *core.Signal[string],
	setTheme, setMaterial func(string),
) core.Node {
	themeItems := make([]base.SelectItem, len(themeChoices))
	for index, choice := range themeChoices {
		themeItems[index] = base.SelectItem{Value: choice.value, Title: choice.title}
	}
	materialItems := make([]base.SelectItem, len(materialChoices))
	for index, choice := range materialChoices {
		materialItems[index] = base.SelectItem{Value: choice.value, Title: choice.title}
	}

	return core.View{
		TestID: "preview-controls",
		Style:  core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8},
		Children: []core.Node{
			previewControlLabel(cx, "主题"),
			previewSelect(cx, "preview-theme", "预览主题", 120, themeItems, theme, setTheme, themeTitle),
			previewControlLabel(cx, "材质"),
			previewSelect(cx, "preview-material", "预览窗口材质", 152, materialItems, material, setMaterial, materialTitle),
			core.View{Style: core.Style{FlexGrow: 1}},
			core.Text{
				TestID: "preview-hint", Content: "保存源文件后自动热更新", MaxLines: 1,
				StyleFunc: func() core.Style {
					return core.Style{FontSize: 11, Color: cx.Palette().TextMuted}
				},
			},
		},
	}
}

// previewControlLabel 是下拉前的短标签。
func previewControlLabel(cx *core.Scope, text string) core.Node {
	return core.Text{
		Content: text, MaxLines: 1,
		StyleFunc: func() core.Style {
			return core.Style{FontSize: 12, Color: cx.Palette().TextMuted}
		},
	}
}

// previewSelect 构造紧凑的下拉控件，颜色跟随当前主题和窗口材质。
func previewSelect(
	cx *core.Scope,
	testID, label string,
	width core.Points,
	items []base.SelectItem,
	value *core.Signal[string],
	onChange func(string),
	title func(string) string,
) base.Select {
	return base.Select{
		TestID: testID,
		Label:  label,
		Items:  func() []base.SelectItem { return items },
		Value: func() *string {
			current := value.Get()
			return &current
		},
		OnChange: func(next *string) {
			if next != nil {
				onChange(*next)
			}
		},
		Style: core.Style{
			Width: core.Pt(width), Height: core.Pt(26),
			Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Symmetric(0, 8), BorderWidth: 1, CornerRadius: 5,
		},
		StyleFunc: func() core.Style {
			palette := cx.Palette()
			background := palette.Surface
			if desktop.ShowsMaterial(cx) {
				background = palette.Surface.Faded(0.82)
			}
			return core.Style{
				Background: background, BorderColor: palette.Border,
				Hover:   &core.Style{Background: palette.SurfaceHover},
				Pressed: &core.Style{Background: palette.SurfacePressed},
				FocusVisible: &core.Style{
					OutlineWidth: 2, OutlineColor: palette.Focus, OutlineOffset: 1,
				},
			}
		},
		Trigger: core.View{
			Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 6, FlexGrow: 1},
			Children: []core.Node{
				core.Text{
					TestID: testID + "-value", ContentFunc: func() string { return title(value.Get()) }, MaxLines: 1,
					StyleFunc: func() core.Style {
						return core.Style{FontSize: 12, Color: cx.Palette().Text, FlexShrink: core.Shrink(1)}
					},
				},
				core.Text{
					Content: "▾", MaxLines: 1,
					StyleFunc: func() core.Style {
						return core.Style{FontSize: 10, Color: cx.Palette().TextMuted}
					},
				},
			},
		},
		PopupStyle: core.Style{BorderWidth: 1, CornerRadius: 6, Padding: core.All(4)},
		PopupStyleFunc: func() core.Style {
			palette := cx.Palette()
			background := palette.Surface
			if desktop.ShowsMaterial(cx) {
				background = palette.Surface.Faded(0.96)
			}
			return core.Style{Background: background, BorderColor: palette.Border}
		},
		ListStyle: core.Style{MaxHeight: core.Pt(200)},
		ItemStyle: core.Style{
			Height: core.Pt(28), Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Symmetric(0, 8), CornerRadius: 4, FontSize: 12,
		},
		ItemStyleFunc: func() core.Style {
			palette := cx.Palette()
			return core.Style{
				Color:    palette.Text,
				Hover:    &core.Style{Background: palette.SurfaceHover},
				Focus:    &core.Style{Background: palette.SurfaceHover},
				Selected: &core.Style{Background: palette.SurfacePressed},
				Pressed:  &core.Style{Background: palette.SurfacePressed},
				FocusVisible: &core.Style{
					OutlineWidth: 2, OutlineColor: palette.Focus, OutlineOffset: -2,
				},
			}
		},
		Offset: 4,
	}
}

// previewSurfaceBackground 让窗口材质在插件没有自绘背景的区域透出。
func previewSurfaceBackground(cx *core.Scope) core.Color {
	palette := cx.Palette()
	if !desktop.ShowsMaterial(cx) || cx.Env().IncreaseContrast() {
		return palette.Background
	}
	if cx.Env().Appearance() != core.AppearanceSystem {
		return palette.Background.Faded(0.72)
	}

	return core.Transparent
}

// previewHeaderBackground 在材质上使用半透明标题栏，避免完全盖住底材。
func previewHeaderBackground(cx *core.Scope) core.Color {
	palette := cx.Palette()
	if !desktop.ShowsMaterial(cx) || cx.Env().IncreaseContrast() {
		return palette.Surface
	}

	return palette.Surface.Faded(0.72)
}

// previewIdentity 返回标题栏中的插件名称、ID 和版本。
func previewIdentity(m manifest.Manifest) string {
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = m.ID
	}
	return fmt.Sprintf("%s · %s · v%s", name, m.ID, m.Version)
}

// previewTitle 返回窗口标题；没有名称时退回插件 ID。
func previewTitle(m manifest.Manifest, development bool) string {
	name := strings.TrimSpace(m.Name)
	if name == "" {
		name = m.ID
	}
	mode := "插件预览"
	if development {
		mode = "本地开发"
	}
	return "NSpark " + mode + " — " + name
}

// shortError 把编译错误压成单行状态文本；完整错误仍由 logger 输出。
func shortError(err error) string {
	if err == nil {
		return ""
	}
	text := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, err.Error())
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > statusLimit {
		text = string(runes[:statusLimit]) + "…"
	}
	return text
}
