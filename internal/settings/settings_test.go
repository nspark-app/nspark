package settings

import (
	"errors"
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

// TestReadSavedWindowMaterial 覆盖固定选项、缺失、损坏和读取失败后的安全默认。
func TestReadSavedWindowMaterial(t *testing.T) {
	t.Parallel()
	failure := errors.New("read refused")
	for _, tc := range []struct {
		name    string
		stored  *string
		loadErr error
		want    desktop.WindowMaterial
	}{
		{name: "缺失", want: desktop.WindowMaterialNone},
		{name: "显式默认", stored: new("none"), want: desktop.WindowMaterialNone},
		{name: "云母", stored: new("mica"), want: desktop.WindowMaterialMica},
		{name: "亚克力", stored: new("acrylic"), want: desktop.WindowMaterialAcrylic},
		{name: "云母alt", stored: new("tabbed"), want: desktop.WindowMaterialTabbed},
		{name: "空值", stored: new(""), want: desktop.WindowMaterialNone},
		{name: "损坏值", stored: new("bogus"), want: desktop.WindowMaterialNone},
		{name: "大小写不匹配", stored: new("Mica"), want: desktop.WindowMaterialNone},
		{name: "视图玻璃不是窗口材质", stored: new("liquid-glass"), want: desktop.WindowMaterialNone},
		{name: "读取失败", stored: new("mica"), loadErr: failure, want: desktop.WindowMaterialNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &hotkeyTestBackend{entries: map[string]string{}, loadErr: tc.loadErr}
			if tc.stored != nil {
				backend.entries[windowMaterialStorageKey] = *tc.stored
			}
			cx := core.NewRoot(core.RootOptions{Storage: core.NewStore(backend)})
			defer cx.Dispose()
			var got desktop.WindowMaterial
			cx.Run(func() { got = ReadSavedWindowMaterial(cx) })
			if got != tc.want {
				t.Fatalf("ReadSavedWindowMaterial() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestSaveWindowMaterial 验证只保存固定材质、默认删键，写入或删除失败保留旧值。
func TestSaveWindowMaterial(t *testing.T) {
	t.Parallel()
	failure := errors.New("write refused")
	for _, tc := range []struct {
		name         string
		material     desktop.WindowMaterial
		writeErr     error
		wantValue    string
		wantMaterial desktop.WindowMaterial
		wantErr      error
	}{
		{name: "云母", material: desktop.WindowMaterialMica, wantValue: "mica", wantMaterial: desktop.WindowMaterialMica},
		{name: "亚克力", material: desktop.WindowMaterialAcrylic, wantValue: "acrylic", wantMaterial: desktop.WindowMaterialAcrylic},
		{name: "云母alt", material: desktop.WindowMaterialTabbed, wantValue: "tabbed", wantMaterial: desktop.WindowMaterialTabbed},
		{name: "默认只删本键", material: desktop.WindowMaterialNone, wantMaterial: desktop.WindowMaterialNone},
		{name: "其他系统材质不落盘", material: desktop.WindowMaterialWindow, wantValue: "mica",
			wantMaterial: desktop.WindowMaterialMica, wantErr: errInvalidWindowMaterial},
		{name: "未知枚举不落盘", material: desktop.WindowMaterial(255), wantValue: "mica",
			wantMaterial: desktop.WindowMaterialMica, wantErr: errInvalidWindowMaterial},
		{name: "写入失败保留旧值", material: desktop.WindowMaterialAcrylic, writeErr: failure, wantValue: "mica",
			wantMaterial: desktop.WindowMaterialMica, wantErr: failure},
		{name: "删除失败保留旧值", material: desktop.WindowMaterialNone, writeErr: failure, wantValue: "mica",
			wantMaterial: desktop.WindowMaterialMica, wantErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &hotkeyTestBackend{
				entries:  map[string]string{windowMaterialStorageKey: "mica", "unrelated": "keep"},
				writeErr: tc.writeErr,
			}
			cx := core.NewRoot(core.RootOptions{Storage: core.NewStore(backend)})
			defer cx.Dispose()
			var (
				gotErr      error
				gotMaterial desktop.WindowMaterial
			)
			cx.Run(func() {
				gotErr = SaveWindowMaterial(cx, tc.material)
				gotMaterial = ReadSavedWindowMaterial(cx)
			})
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("SaveWindowMaterial() = %v，期望 %v", gotErr, tc.wantErr)
			}
			stored, exists := backend.entries[windowMaterialStorageKey]
			if stored != tc.wantValue || exists != (tc.wantValue != "") {
				t.Fatalf("保存窗口材质 = %q（存在 %v），期望 %q", stored, exists, tc.wantValue)
			}
			if gotMaterial != tc.wantMaterial {
				t.Fatalf("保存后可读材质 = %v，期望 %v", gotMaterial, tc.wantMaterial)
			}
			if backend.entries["unrelated"] != "keep" {
				t.Fatal("窗口材质保存修改了无关配置")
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

// TestWindowMaterialSettingAndSharedKV 验证真实下拉、同应用 KV 同步和局部更新。
func TestWindowMaterialSettingAndSharedKV(t *testing.T) {
	var (
		cx                *core.Scope
		touches, canceled int
		saveErr           error
	)
	otherID := "settings-material-other-" + t.Name()
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		openSettingsTestContent(t, scope, Content(scope, Options{Plugins: InstallViewOptions{
			Touch:  func() { touches++ },
			Cancel: func() { canceled++ },
		}}))
		desktop.OpenWindow(scope, desktop.WindowOptions{Title: "另一设置实例", Width: Width, Height: Height},
			func(view *core.Scope) core.Node {
				return core.View{TestID: otherID, Children: []core.Node{Content(scope)(view)}}
			})
	}, testDesktopEnvironment())

	surface := settingsTestSurface(t, app)
	other := app.Surface("id:" + otherID)
	rootID := surface.Find("id:app-settings").ID
	triggerID := surface.Find("id:app-settings-window-material").ID
	assertTitle := func(want string) {
		t.Helper()
		for _, instance := range []*nsgotest.Surface{surface, other} {
			if got := instance.Find("id:app-settings-window-material-value").Text; got != want {
				t.Fatalf("窗口材质触发器 = %q，期望 %q", got, want)
			}
		}
		if surface.Find("id:app-settings").ID != rootID || surface.Find("id:app-settings-window-material").ID != triggerID {
			t.Fatal("材质 KV 变更重挂了设置正文或下拉")
		}
		if canceled != 0 {
			t.Fatalf("材质 KV 变更取消设置会话 %d 次", canceled)
		}
	}
	assertTitle("默认")
	if materialY, themeY := surface.Find("id:app-settings-window-material").Bounds().Origin.Y,
		surface.Find("id:app-settings-theme").Bounds().Origin.Y; materialY <= themeY {
		t.Fatal("窗口材质行未放在主题行下方")
	}

	// 当前默认：先打开下拉核对全部选项，再下移一次选择云母。
	surface.Focus("id:app-settings-window-material")
	surface.Key("down")
	items := surface.Query("role:option")
	wantTitles := []string{"默认", "云母", "亚克力", "云母（Mica Alt）"}
	if len(items) != len(wantTitles) {
		t.Fatalf("窗口材质选项数 = %d，期望 %d", len(items), len(wantTitles))
	}
	for index, want := range wantTitles {
		if got := items[index].Props.Label; got != want {
			t.Fatalf("窗口材质选项 %d = %q，期望 %q", index, got, want)
		}
	}
	if !surface.Find("role:option /^默认$/").Props.Selected {
		t.Fatal("默认选项未选中")
	}
	surface.Key("down")
	surface.Key("enter")
	assertTitle("云母")
	if stored, ok := app.Storage().GetItem(windowMaterialStorageKey); !ok || stored != "mica" {
		t.Fatalf("下拉保存材质 = %q（存在 %v），期望 mica", stored, ok)
	}
	if touches != 1 {
		t.Fatalf("材质选择续期 %d 次，期望 1 次", touches)
	}

	// 另一设置实例从云母选择亚克力，当前实例的文字和选中状态同步。
	other.Focus("id:app-settings-window-material")
	other.Key("down")
	other.Key("down")
	other.Key("enter")
	assertTitle("亚克力")
	surface.Focus("id:app-settings-window-material")
	surface.Key("down")
	acrylic := surface.Find("role:option /^亚克力$/")
	if !acrylic.Props.Selected {
		t.Fatal("同应用另一实例保存后下拉选中状态未同步")
	}

	// 展开期间外部保存仍只更新文字和选中项，不关闭下拉或销毁选择节点。
	app.Post(func() { saveErr = SaveWindowMaterial(cx, desktop.WindowMaterialTabbed) })
	app.Settle()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	assertTitle("云母（Mica Alt）")
	if got := surface.Find("role:option /^亚克力$/"); got.ID != acrylic.ID || got.Props.Selected {
		t.Fatal("外部材质保存重建下拉或保留了旧选中项")
	}
	if !surface.Find("role:option /^云母（Mica Alt）$/").Props.Selected {
		t.Fatal("外部保存后的 Mica Alt 选中状态未同步")
	}
	surface.Key("escape")

	app.Post(func() { saveErr = SaveWindowMaterial(cx, desktop.WindowMaterialNone) })
	app.Settle()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	assertTitle("默认")
	if stored, ok := app.Storage().GetItem(windowMaterialStorageKey); ok {
		t.Fatalf("恢复默认仍保存了 %q", stored)
	}
	app.Post(func() { saveErr = cx.Storage().SetItem(windowMaterialStorageKey, "liquid-glass") })
	app.Settle()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	assertTitle("默认")
	if touches != 1 {
		t.Fatalf("其他实例或外部 KV 变更重复续期，实际 %d 次", touches)
	}
}

// TestWindowMaterialSaveFailureHonest 验证保存失败保留原选择，重试成功才续期。
func TestWindowMaterialSaveFailureHonest(t *testing.T) {
	var (
		cx                *core.Scope
		touches, canceled int
		cleanupErr        error
	)
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		openSettingsTestContent(t, scope, Content(scope, Options{Plugins: InstallViewOptions{
			Touch:  func() { touches++ },
			Cancel: func() { canceled++ },
		}}))
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{
		windowMaterialStorageKey: "mica",
		"bloat":                  strings.Repeat("x", core.StorageQuota+1),
	}))

	surface := settingsTestSurface(t, app)
	rootID := surface.Find("id:app-settings").ID
	surface.Focus("id:app-settings-window-material")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter") // 从云母切换亚克力，因存储配额拒绝而失败。

	if got := surface.WaitFor("id:app-settings-save-error", time.Second).Text; got != appearanceSaveFailedMessage {
		t.Fatalf("材质保存失败文案 = %q", got)
	}
	if stored, ok := app.Storage().GetItem(windowMaterialStorageKey); !ok || stored != "mica" {
		t.Fatalf("保存失败覆盖了旧材质：%q（存在 %v）", stored, ok)
	}
	if got := surface.Find("id:app-settings-window-material-value").Text; got != "云母" {
		t.Fatalf("材质保存失败后乐观改变显示为 %q", got)
	}
	if touches != 0 || canceled != 0 || surface.Find("id:app-settings").ID != rootID {
		t.Fatalf("保存失败改变会话：touches=%d canceled=%d", touches, canceled)
	}
	surface.Focus("id:app-settings-window-material")
	surface.Key("down")
	if !surface.Find("role:option /^云母$/").Props.Selected {
		t.Fatal("材质保存失败后下拉选中状态乐观改变")
	}
	surface.Key("escape")

	// 去掉测试配额占用后再次选择，失败提示清除，不需要重建正文。
	app.Post(func() {
		cx.Storage().RemoveItem("bloat")
		cleanupErr = cx.Storage().Err()
	})
	app.Settle()
	if cleanupErr != nil {
		t.Fatal(cleanupErr)
	}
	surface.Focus("id:app-settings-window-material")
	surface.Key("down")
	surface.Key("down")
	surface.Key("enter")
	if got := surface.Find("id:app-settings-window-material-value").Text; got != "亚克力" {
		t.Fatalf("材质重试成功后显示 = %q", got)
	}
	if surface.Exists("id:app-settings-save-error") || touches != 1 || canceled != 0 {
		t.Fatalf("材质保存成功未清除失败状态：touches=%d canceled=%d", touches, canceled)
	}
}

// TestSettingsColorsNeutral 验证基础配色为中性灰，危险操作仍保留语义色。
func TestSettingsColorsNeutral(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dark bool
		want settingsTheme
	}{
		{name: "浅色", want: settingsTheme{
			background: core.RGB(0xF5F5F5), card: core.RGB(0xFCFCFC), control: core.RGB(0xFCFCFC),
			text: core.RGB(0x222222), subtle: core.RGB(0x666666), border: core.RGB(0xD6D6D6),
			hover: core.RGB(0xEEEEEE), selected: core.RGB(0xE4E4E4), danger: core.RGB(0xB3261E),
		}},
		{name: "深色", dark: true, want: settingsTheme{
			background: core.RGB(0x202020), card: core.RGB(0x282828), control: core.RGB(0x282828),
			text: core.RGB(0xF2F2F2), subtle: core.RGB(0xAAAAAA), border: core.RGB(0x484848),
			hover: core.RGB(0x333333), selected: core.RGB(0x3D3D3D), danger: core.RGB(0xF2B8B5),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := settingsColorsFor(tc.dark); got != tc.want {
				t.Fatalf("设置基础配色 = %+v，期望 %+v", got, tc.want)
			}
		})
	}
}

// settingsMaterialTestColors 明确列出参考叠色，不通过生产选择逻辑反推期望。
func settingsMaterialTestColors(dark bool) (card, control core.Color) {
	if dark {
		return core.RGBA(0xFFFFFF, 0.04), core.RGBA(0xFFFFFF, 0.06)
	}
	return core.RGBA(0xFFFFFF, 0.50), core.RGBA(0xFFFFFF, 0.60)
}

// TestSettingsMaterialAppearanceControls 验证展开的下拉、选中项与卡片原位响应，
// 没有实际材质/高对比度仍用实色；材质状态不改变节点、焦点或保存值。
func TestSettingsMaterialAppearanceControls(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("材质报告模型仅在无头测试中设置，原生视觉需单独实机验证")
	}
	for _, theme := range []struct {
		name string
		dark bool
	}{
		{name: "浅色"},
		{name: "深色", dark: true},
	} {
		t.Run(theme.name, func(t *testing.T) {
			const title = "外观叠色测试"
			app := nsgotest.StartApp(t, func(scope *core.Scope) {
				desktop.OpenWindow(scope, desktop.WindowOptions{Title: title, Width: Width, Height: Height}, Content(scope))
			}, nsgotest.Environment(core.Environment{
				OS: core.OSWindows, Idiom: core.IdiomDesktop, Dark: theme.dark,
			}))
			surface := app.Surface("title:" + title)
			rootID := surface.Find("id:app-settings").ID
			cardID := surface.Find("id:app-settings-appearance").ID
			themeID := surface.Find("id:app-settings-theme").ID
			materialID := surface.Find("id:app-settings-window-material").ID
			surface.Focus("id:app-settings-theme")
			surface.Key("down")
			optionID := surface.Find("role:option /^跟随系统$/").ID

			for _, tc := range []struct {
				name     string
				material desktop.WindowMaterial
				contrast bool
			}{
				{name: "默认实色"},
				{name: "云母叠色", material: desktop.WindowMaterialMica},
				{name: "高对比回退", material: desktop.WindowMaterialMica, contrast: true},
				{name: "恢复亚克力叠色", material: desktop.WindowMaterialAcrylic},
				{name: "无实际材质"},
			} {
				// 外层用例拥有这张图；内层只断言快照，不执行会触发 Settle 的查询。
				app.SetWindowEnvironment(title, func(env *core.Environment) {
					env.WindowMaterial, env.IncreaseContrast = tc.material, tc.contrast
				})
				root := *surface.Find("id:app-settings")
				sidebar := *surface.Find("id:app-settings-sidebar")
				cardView := *surface.Find("id:app-settings-appearance")
				themeView := *surface.Find("id:app-settings-theme")
				materialView := *surface.Find("id:app-settings-window-material")
				option := *surface.Find("role:option /^跟随系统$/")
				t.Run(tc.name, func(t *testing.T) {
					colors := settingsColorsFor(theme.dark)
					background, card, control := colors.background, colors.card, colors.control
					overlay := tc.material != desktop.WindowMaterialNone && !tc.contrast
					if overlay {
						background = core.Transparent
						card, control = settingsMaterialTestColors(theme.dark)
					}
					for _, want := range []struct {
						selector string
						view     nsgotest.View
						color    core.Color
					}{
						{selector: "id:app-settings", view: root, color: background},
						{selector: "id:app-settings-sidebar", view: sidebar, color: card},
						{selector: "id:app-settings-appearance", view: cardView, color: card},
						{selector: "id:app-settings-theme", view: themeView, color: control},
						{selector: "id:app-settings-window-material", view: materialView, color: control},
					} {
						got := want.view
						if got.Style.Background != want.color || got.Style.Opacity != 1 {
							t.Fatalf("%s 底色/不透明度 = %#x/%v，期望 %#x/1",
								want.selector, got.Style.Background, got.Style.Opacity, want.color)
						}
					}
					_, _, _, alpha := option.Style.Background.Components()
					if option.ID != optionID || !option.Props.Selected || option.Style.Opacity != 1 {
						t.Fatal("材质切换重挂下拉、丢失选中状态或淡化了选项文字")
					}
					translucent := alpha > 0 && alpha < 1
					if overlay != translucent || !overlay && alpha != 1 {
						t.Fatalf("下拉选项状态色 alpha = %v，叠色应启用 %v", alpha, overlay)
					}
					if root.ID != rootID || cardView.ID != cardID || themeView.ID != themeID || materialView.ID != materialID {
						t.Fatal("材质/高对比度变化重挂了外观设置控件")
					}
				})
			}
			surface.Key("escape")
			trigger := surface.Find("id:app-settings-theme")
			if !trigger.Focused || trigger.Style.Outline.Width != 2 {
				t.Fatal("关闭下拉后未保留原控件焦点和可读描边")
			}
			if surface.Find("id:app-settings-window-material-value").Text != "默认" {
				t.Fatal("实际材质报告冒充了用户保存值")
			}
		})
	}
}

// TestSettingsMaterialSurfacesAndPreview 验证实际 ShowsMaterial 的真/假局部改背景，
// 不重挂正文或插件预览；保存值本身不能冒充窗口已经显示材质。
func TestSettingsMaterialSurfacesAndPreview(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("材质报告模型仅在无头测试中设置，原生视觉需单独实机验证")
	}
	preview := install.Preview{
		Manifest: manifest.Manifest{ID: "example.material", Name: "材质生命周期测试", Version: "1.0.0"},
	}
	state := installflow.State{Phase: installflow.Previewing, Preview: &preview}
	var (
		cx, windowView *core.Scope
		canceled       int
		saveErr        error
	)
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		cx = scope
		desktop.OpenWindow(scope, desktop.WindowOptions{
			Title: "材质表面测试", Width: Width, Height: Height,
		}, func(view *core.Scope) core.Node {
			windowView = view
			return Content(scope, Options{
				Section: core.NewSignal(view, SectionPlugins),
				Plugins: InstallViewOptions{
					State:  func() installflow.State { return state },
					Cancel: func() { canceled++ },
				},
			})(view)
		})
	}, testDesktopEnvironment())
	surface := app.Surface("title:材质表面测试")
	surface.Press("id:plugin-risk-open")
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	rootID := surface.Find("id:app-settings").ID
	sidebarID := surface.Find("id:app-settings-sidebar").ID
	previewID := surface.Find("id:plugin-preview").ID
	riskID := surface.Find("id:plugin-risk-dialog").ID
	assertSurface := func(showsMaterial, dark bool) {
		t.Helper()
		var shows, contrast bool
		app.Post(func() {
			shows = desktop.ShowsMaterial(windowView)
			contrast = windowView.Env().IncreaseContrast()
		})
		app.Settle()
		if shows != showsMaterial {
			t.Fatalf("实际 ShowsMaterial = %v，期望 %v", shows, showsMaterial)
		}
		colors := settingsColorsFor(dark)
		background, card, info := colors.background, colors.card, colors.background
		control, popup := colors.control, colors.card
		if showsMaterial && !contrast {
			background = core.Transparent
			card, control = settingsMaterialTestColors(dark)
			info = card
			popup = colors.background.Faded(0.96)
		}
		for _, tc := range []struct {
			selector string
			want     core.Color
		}{
			{selector: "id:app-settings", want: background},
			{selector: "id:app-settings-sidebar", want: card},
			{selector: "id:plugin-preview", want: card},
			{selector: "id:plugin-preview-info", want: info},
			{selector: "id:plugin-preview-cancel", want: control},
			{selector: "id:plugin-risk-dialog", want: popup},
			{selector: "id:plugin-risk-cancel", want: control},
			// 安装及危险确认保留实色语义，不让文字跟着半透明化。
			{selector: "id:plugin-risk-open", want: colors.text},
			{selector: "id:plugin-risk-confirm", want: colors.danger},
		} {
			got := surface.Find(tc.selector)
			if got.Style.Background != tc.want || got.Style.Opacity != 1 {
				t.Fatalf("%s 底色/不透明度 = %#x/%v，期望 %#x/1",
					tc.selector, got.Style.Background, got.Style.Opacity, tc.want)
			}
		}
		if canceled != 0 {
			t.Fatalf("材质变化取消预览 %d 次", canceled)
		}
	}
	assertStable := func() {
		t.Helper()
		if surface.Find("id:app-settings").ID != rootID || surface.Find("id:app-settings-sidebar").ID != sidebarID ||
			surface.Find("id:plugin-preview").ID != previewID || surface.Find("id:plugin-risk-dialog").ID != riskID {
			t.Fatal("材质变化重挂了正文、侧栏、预览或风险弹层")
		}
	}
	assertSurface(false, false)
	app.Post(func() { saveErr = SaveWindowMaterial(cx, desktop.WindowMaterialMica) })
	app.Settle()
	if saveErr != nil {
		t.Fatal(saveErr)
	}
	assertSurface(false, false)
	assertStable()

	// 测试宿主报告窗口实际显示底材；不要求 headless 模型执行 DWM 效果。
	for _, material := range []desktop.WindowMaterial{
		desktop.WindowMaterialMica, desktop.WindowMaterialAcrylic, desktop.WindowMaterialTabbed, desktop.WindowMaterialNone,
	} {
		app.SetWindowEnvironment("材质表面测试", func(env *core.Environment) { env.WindowMaterial = material })
		assertSurface(material != desktop.WindowMaterialNone, false)
		assertStable()
	}

	app.Post(func() { cx.SetAppearance(core.AppearanceDark) })
	app.Settle()
	assertSurface(false, true)
	rootID = surface.Find("id:app-settings").ID
	sidebarID = surface.Find("id:app-settings-sidebar").ID
	previewID = surface.Find("id:plugin-preview").ID
	riskID = surface.Find("id:plugin-risk-dialog").ID
	app.SetWindowEnvironment("材质表面测试", func(env *core.Environment) {
		env.WindowMaterial = desktop.WindowMaterialMica
	})
	assertSurface(true, true)
	assertStable()
	// 即使底材仍报告可见，高对比度也只更新实色样式，不销毁当前确认层。
	app.SetWindowEnvironment("材质表面测试", func(env *core.Environment) {
		env.IncreaseContrast = true
	})
	assertSurface(true, true)
	assertStable()
	app.SetWindowEnvironment("材质表面测试", func(env *core.Environment) {
		env.IncreaseContrast = false
	})
	assertSurface(true, true)
	assertStable()
	app.SetWindowEnvironment("材质表面测试", func(env *core.Environment) {
		env.WindowMaterial = desktop.WindowMaterialNone
	})
	assertSurface(false, true)
	assertStable()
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
