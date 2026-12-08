package settings

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestMain 注册 NSGo 官方测试入口。
func TestMain(m *testing.M) { nsgotest.Main(m) }

// testDesktopEnvironment 让无头测试按 Windows 桌面应用启动，窗口才会真实打开。
func testDesktopEnvironment() nsgotest.Option {
	return nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop})
}

// openSettingsTestContent 只创建承载正文的测试 panel，不模拟应用组合层。
// Holder 测试在 content 的稳定 Scope 内创建 Holder，保证 Place 属于同一棵树。
func openSettingsTestContent(t *testing.T, cx *core.Scope, content func(*core.Scope) core.Node) *desktop.Window {
	t.Helper()
	panel := desktop.OpenPanel(cx, desktop.PanelOptions{Width: 800, Height: 556}, func(view *core.Scope) core.Node {
		return core.View{
			TestID: "settings-test-panel-" + t.Name(),
			Style:  core.Style{Width: core.Pct(100), Height: core.Pct(100)},
			Children: []core.Node{
				content(view),
			},
		}
	})
	if panel == nil {
		t.Fatal("设置正文测试 panel 未创建")
	}
	panel.Show()
	return panel
}

// settingsTestSurface 按测试独有的根标识选择 panel，不依赖窗口标题或顺序。
func settingsTestSurface(t *testing.T, app *nsgotest.App) *nsgotest.Surface {
	t.Helper()
	return app.Surface("id:settings-test-panel-" + t.Name())
}

// appAppearance 在应用作用域读取当前外观；Post 保证读取发生在图线程。
func appAppearance(t *testing.T, app *nsgotest.App, cx *core.Scope) core.Appearance {
	t.Helper()
	got := make(chan core.Appearance, 1)
	app.Post(func() { got <- cx.Env().Appearance() })
	app.Settle()
	select {
	case appearance := <-got:
		return appearance
	default:
		t.Fatal("未能读取应用外观")
		return core.AppearanceSystem
	}
}

func TestApplySavedAppearance(t *testing.T) {
	cases := []struct {
		name   string
		stored *string
		want   core.Appearance
	}{
		{name: "无保存值跟随系统", want: core.AppearanceSystem},
		{name: "保存浅色", stored: new(appearanceLightValue), want: core.AppearanceLight},
		{name: "保存深色", stored: new(appearanceDarkValue), want: core.AppearanceDark},
		{name: "异常值回到系统默认", stored: new("sepia"), want: core.AppearanceSystem},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cx *core.Scope
			options := []nsgotest.Option{testDesktopEnvironment()}
			if tc.stored != nil {
				options = append(options, nsgotest.Storage(map[string]string{
					appearanceStorageKey: *tc.stored,
				}))
			}
			app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, options...)

			app.Post(func() { ApplySavedAppearance(cx) })
			app.Settle()
			if got := appAppearance(t, app, cx); got != tc.want {
				t.Fatalf("应用外观 = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestAppSettingsContentControlsAndHolder 验证主题操作及同一正文离开后返回的状态。
func TestAppSettingsContentControlsAndHolder(t *testing.T) {
	var cx *core.Scope
	var shown *core.Signal[bool]
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		openSettingsTestContent(t, scope, func(view *core.Scope) core.Node {
			shown = core.NewSignal(view, true)
			held := core.NewHolder(view, Content(scope))
			return core.Show{
				When: shown.Get,
				Then: func(*core.Scope) core.Node { return held.Place() },
				Else: func(*core.Scope) core.Node {
					return core.Text{TestID: "settings-test-other-content", Content: "其他正文"}
				},
			}
		})
	}, testDesktopEnvironment())

	surface := settingsTestSurface(t, app)
	surfaceID := surface.Config().ID
	assertBackgroundFillsContent := func() {
		t.Helper()
		bounds := surface.Find("id:app-settings").Bounds().Size
		if bounds.Width != 800 || bounds.Height != 556 {
			t.Fatalf("设置背景仅覆盖 %v，正文大小为 800×556", bounds)
		}
	}
	assertBackgroundFillsContent()
	surface.Find("id:app-settings-theme")

	// 当前为跟随系统：打开下拉后连续下移到“深色”，回车保存。
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter")

	if value, ok := app.Storage().GetItem(appearanceStorageKey); !ok || value != appearanceDarkValue {
		t.Fatalf("保存外观 = %q（存在 %v），期望 %q", value, ok, appearanceDarkValue)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceDark {
		t.Fatalf("应用外观 = %v，期望深色", got)
	}
	assertBackgroundFillsContent()

	// 分组由 Content 自己维护；离开后重新 Place 必须保留，不重新默认到外观。
	surface.Press("id:app-settings-nav-plugins")
	surface.WaitFor("id:plugin-status", time.Second)
	app.Post(func() { shown.Set(false) })
	app.Settle()
	surface.WaitForGone("id:app-settings", time.Second)
	surface.Find("id:settings-test-other-content")
	app.Post(func() { shown.Set(true) })
	app.Settle()
	surface.WaitFor("id:plugin-status", time.Second)
	if surface.Exists("id:app-settings-appearance") {
		t.Fatal("Holder 返回后分组重置为外观")
	}
	if settingsTestSurface(t, app).Config().ID != surfaceID {
		t.Fatal("Holder 返回后不再使用同一 surface")
	}
	if value, ok := app.Storage().GetItem(appearanceStorageKey); !ok || value != appearanceDarkValue {
		t.Fatalf("Holder 返回后保存外观 = %q（存在 %v），期望深色", value, ok)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceDark {
		t.Fatalf("Holder 返回后应用外观 = %v，期望深色", got)
	}
	assertBackgroundFillsContent()
	surface.Press("id:app-settings-nav-appearance")
	surface.Find("text:深色")

	// 恢复默认：当前为深色，打开下拉后两次上移到“跟随系统”。
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("up")
	surface.Key("up")
	surface.Key("enter")

	if value, ok := app.Storage().GetItem(appearanceStorageKey); ok {
		t.Fatalf("恢复默认后仍保存了 %q", value)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceSystem {
		t.Fatalf("恢复默认后外观 = %v，期望跟随系统", got)
	}
}

// TestAppSettingsContentLifecycle 验证隐藏、Holder 离开及主题重绘不清理预览，
// 只有稳定内容真正 Dispose 才调用 Cancel，重复 Dispose 不重复清理。
func TestAppSettingsContentLifecycle(t *testing.T) {
	preview := install.Preview{
		Manifest: manifest.Manifest{ID: "example.lifecycle", Name: "生命周期测试", Version: "1.0.0"},
	}
	state := installflow.State{Phase: installflow.Previewing, Preview: &preview}
	var cx *core.Scope
	var held *core.Holder
	var shown *core.Signal[bool]
	var panel *desktop.Window
	var canceled int
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		panel = openSettingsTestContent(t, scope, func(view *core.Scope) core.Node {
			shown = core.NewSignal(view, true)
			held = core.NewHolder(view, Content(scope, Options{
				Section: core.NewSignal(view, SectionPlugins),
				Plugins: InstallViewOptions{
					State:  func() installflow.State { return state },
					Cancel: func() { canceled++ },
				},
			}))
			return core.Show{
				When: shown.Get,
				Then: func(*core.Scope) core.Node { return held.Place() },
			}
		})
	}, testDesktopEnvironment())

	surface := settingsTestSurface(t, app)
	surface.Find("id:plugin-preview")
	surface.Press("id:plugin-risk-open")
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	if canceled != 0 {
		t.Fatalf("展示预览或风险弹层调用 Cancel %d 次", canceled)
	}

	// 主题重绘保留同一预览与风险弹层，也不能触发短命 Scope 的清理。
	app.Post(func() { cx.SetAppearance(core.AppearanceDark) })
	app.Settle()
	surface.Find("id:plugin-preview")
	surface.Find("id:plugin-risk-dialog")
	if canceled != 0 {
		t.Fatalf("主题重绘调用 Cancel %d 次", canceled)
	}

	app.Post(panel.Hide)
	app.Settle()
	if canceled != 0 {
		t.Fatalf("隐藏测试 panel 调用 Cancel %d 次", canceled)
	}
	app.Post(panel.Show)
	app.Settle()
	surface.Find("id:plugin-risk-dialog")

	// Place 离开树时预览和弹层都隐藏；Holder 仍拥有内容，不取消会话。
	app.Post(func() { shown.Set(false) })
	app.Settle()
	surface.WaitForGone("id:app-settings", time.Second)
	surface.WaitForGone("id:plugin-risk-dialog", time.Second)
	if canceled != 0 {
		t.Fatalf("Holder 不显示时调用 Cancel %d 次", canceled)
	}
	app.Post(func() { shown.Set(true) })
	app.Settle()
	surface.WaitFor("id:plugin-preview", time.Second)
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	if canceled != 0 {
		t.Fatalf("Holder 返回时调用 Cancel %d 次", canceled)
	}

	app.Post(held.Dispose)
	app.Settle()
	surface.WaitForGone("id:app-settings", time.Second)
	surface.WaitForGone("id:plugin-risk-dialog", time.Second)
	if canceled != 1 {
		t.Fatalf("真正销毁内容调用 Cancel %d 次，期望 1 次", canceled)
	}
	app.Post(held.Dispose)
	app.Settle()
	if canceled != 1 {
		t.Fatalf("重复 Dispose 调用 Cancel %d 次，期望仍为 1 次", canceled)
	}
}

// TestRefreshPluginsOnSection 验证托盘与侧栏共用规则：空闲时刷新，忙碌或已有预览时跳过。
func TestRefreshPluginsOnSection(t *testing.T) {
	preview := install.Preview{Manifest: manifest.Manifest{ID: "example.refresh"}}
	cases := []struct {
		name  string
		state installflow.State
		want  int
	}{
		{name: "空闲刷新", state: installflow.State{Phase: installflow.Idle}, want: 1},
		{name: "忙碌跳过", state: installflow.State{Phase: installflow.Preparing}, want: 0},
		{name: "预览跳过", state: installflow.State{Phase: installflow.Previewing, Preview: &preview}, want: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			refreshes := 0
			RefreshPluginsOnSection(InstallViewOptions{
				State:   func() installflow.State { return tc.state },
				Refresh: func() { refreshes++ },
			})
			if refreshes != tc.want {
				t.Fatalf("刷新次数 = %d，期望 %d", refreshes, tc.want)
			}
		})
	}

	// 未注入宿主状态或刷新动作时保持无操作。
	RefreshPluginsOnSection(InstallViewOptions{})
	RefreshPluginsOnSection(InstallViewOptions{Refresh: func() {}})
}

func TestAppSettingsSaveFailureHonest(t *testing.T) {
	// 预置超过存储配额的数据，让后续写入必然失败。
	bloat := strings.Repeat("x", core.StorageQuota+1)
	var cx *core.Scope
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		openSettingsTestContent(t, scope, Content(scope))
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"bloat": bloat}))

	surface := settingsTestSurface(t, app)
	surface.Focus("id:app-settings-theme")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter") // 浅色

	surface.WaitFor("id:app-settings-save-error", time.Second)
	if value, ok := app.Storage().GetItem(appearanceStorageKey); ok {
		t.Fatalf("保存失败时不应写入外观设置，实际保存了 %q", value)
	}
	if got := appAppearance(t, app, cx); got != core.AppearanceSystem {
		t.Fatalf("保存失败后外观 = %v，期望保持跟随系统", got)
	}
}
