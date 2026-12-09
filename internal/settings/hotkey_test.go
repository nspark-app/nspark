package settings

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestNormalizeHotkey 把 Windows 支持范围、规范顺序和明确拒绝的格式作为标量合同。
func TestNormalizeHotkey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value string
		want  string
	}{
		{name: "默认组合", value: "alt+space", want: DefaultHotkey},
		{name: "大小写与加号空白", value: "  ALT + Ctrl + K  ", want: "ctrl+alt+k"},
		{name: "修饰键规范顺序", value: "META+SHIFT+ALT+CTRL+9", want: "ctrl+alt+shift+meta+9"},
		{name: "独立功能键", value: "F1", want: "f1"},
		{name: "最大功能键", value: "f24", want: "f24"},
		{name: "F12由系统决定注册", value: "f12", want: "f12"},
		{name: "修饰功能键", value: "alt+f15", want: "alt+f15"},
		{name: "按键标点", value: "ctrl+;", want: "ctrl+;"},
		{name: "Windows等号键", value: "ctrl+=", want: "ctrl+="},
		{name: "加号别名", value: "ctrl+plus", want: "ctrl+plus"},
		{name: "减号别名", value: "ctrl+minus", want: "ctrl+minus"},
		{name: "反斜杠", value: "alt+\\", want: "alt+\\"},
		{name: "方向键组合", value: "ctrl+left", want: "ctrl+left"},
		{name: "Tab组合", value: "ctrl+tab", want: "ctrl+tab"},
		{name: "Shift单修饰", value: "shift+a", want: "shift+a"},
		{name: "Windows修饰", value: "meta+k", want: "meta+k"},
		{name: "空值"},
		{name: "空白", value: "  "},
		{name: "裸字母", value: "k"},
		{name: "裸空格", value: "space"},
		{name: "裸标点", value: ";"},
		{name: "Esc取消", value: "escape"},
		{name: "Esc组合也取消", value: "ctrl+escape"},
		{name: "双击Ctrl不支持", value: "ctrl+ctrl"},
		{name: "仅修饰键", value: "ctrl+shift"},
		{name: "重复修饰", value: "ctrl+alt+CTRL+k"},
		{name: "尾部加号", value: "ctrl+"},
		{name: "中间空键", value: "ctrl++k"},
		{name: "裸加号", value: "+"},
		{name: "加号字面值", value: "ctrl++"},
		{name: "主键位于修饰前", value: "k+ctrl"},
		{name: "未知修饰键", value: "hyper+k"},
		{name: "多步序列", value: "ctrl+k ctrl+c"},
		{name: "内部空格不能吞掉", value: "ctrl+sp ace"},
		{name: "NSGo不支持Insert", value: "ctrl+insert"},
		{name: "NSGo不支持锁定键", value: "ctrl+capslock"},
		{name: "超范围功能键", value: "ctrl+f25"},
		{name: "非规范功能键", value: "f01"},
		{name: "负功能键", value: "f-1"},
		{name: "超长输入", value: strings.Repeat("ctrl+", 50) + "k"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NormalizeHotkey(tc.value)
			if got != tc.want || ok != (tc.want != "") {
				t.Fatalf("NormalizeHotkey(%q) = %q, %v，期望 %q, %v", tc.value, got, ok, tc.want, tc.want != "")
			}
			if ok {
				if again, valid := NormalizeHotkey(got); !valid || again != got {
					t.Fatalf("规范化不幂等：%q → %q (%v)", got, again, valid)
				}
			}
		})
	}
}

// hotkeyTestBackend 用隔离内存后端注入读取、写入和删除失败，不读实际用户配置。
type hotkeyTestBackend struct {
	entries  map[string]string
	loadErr  error
	writeErr error
}

func (b *hotkeyTestBackend) Load() (map[string]string, error) {
	return maps.Clone(b.entries), b.loadErr
}
func (b *hotkeyTestBackend) Write(change core.StorageChange) { _ = b.WriteErr(change) }
func (b *hotkeyTestBackend) WriteErr(change core.StorageChange) error {
	if b.writeErr != nil {
		return b.writeErr
	}
	switch change.Op {
	case core.StorageSet:
		b.entries[change.Key] = change.Value
	case core.StorageRemove:
		delete(b.entries, change.Key)
	case core.StorageClear:
		clear(b.entries)
	}
	return nil
}

// TestReadSavedHotkey 覆盖合法保存、旧值损坏和读取错误后的安全默认。
func TestReadSavedHotkey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		value   string
		loadErr error
		want    string
	}{
		{name: "缺失", want: DefaultHotkey},
		{name: "保存替代组合", value: "ctrl+space", want: "ctrl+space"},
		{name: "保存文本规范化", value: "SHIFT+CTRL+K", want: "ctrl+shift+k"},
		{name: "损坏值", value: "ctrl+ctrl", want: DefaultHotkey},
		{name: "不支持的旧键", value: "alt+insert", want: DefaultHotkey},
		{name: "读取失败", value: "ctrl+k", loadErr: errors.New("read refused"), want: DefaultHotkey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &hotkeyTestBackend{entries: map[string]string{}, loadErr: tc.loadErr}
			if tc.value != "" {
				backend.entries[hotkeyStorageKey] = tc.value
			}
			cx := core.NewRoot(core.RootOptions{Storage: core.NewStore(backend)})
			defer cx.Dispose()
			var got string
			cx.Run(func() { got = ReadSavedHotkey(cx) })
			if got != tc.want {
				t.Fatalf("ReadSavedHotkey() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestSaveHotkey 保证接口接受后保留规范值，恢复默认只删本键，失败不覆盖旧配置。
func TestSaveHotkey(t *testing.T) {
	t.Parallel()
	failure := errors.New("write refused")
	for _, tc := range []struct {
		name     string
		value    string
		writeErr error
		want     string
		wantErr  error
	}{
		{name: "规范保存", value: "Alt + CTRL + K", want: "ctrl+alt+k"},
		{name: "恢复默认", value: "Alt+Space"},
		{name: "非法组合不落盘", value: "ctrl++k", want: "ctrl+space", wantErr: errInvalidHotkey},
		{name: "写入失败保留旧值", value: "ctrl+k", writeErr: failure, want: "ctrl+space", wantErr: failure},
		{name: "删除失败保留旧值", value: DefaultHotkey, writeErr: failure, want: "ctrl+space", wantErr: failure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &hotkeyTestBackend{
				entries:  map[string]string{hotkeyStorageKey: "ctrl+space", "unrelated": "keep"},
				writeErr: tc.writeErr,
			}
			cx := core.NewRoot(core.RootOptions{Storage: core.NewStore(backend)})
			defer cx.Dispose()
			var gotErr error
			cx.Run(func() { gotErr = SaveHotkey(cx, tc.value) })
			if !errors.Is(gotErr, tc.wantErr) {
				t.Fatalf("SaveHotkey() = %v，期望 %v", gotErr, tc.wantErr)
			}
			if value := backend.entries[hotkeyStorageKey]; value != tc.want {
				t.Fatalf("后端组合 = %q，期望 %q", value, tc.want)
			}
			if tc.want == "" {
				if _, ok := backend.entries[hotkeyStorageKey]; ok {
					t.Fatal("恢复默认必须删除键，不保存空字符串")
				}
			}
			if backend.entries["unrelated"] != "keep" {
				t.Fatal("快捷键保存修改了无关配置")
			}
			cx.Run(func() {
				want := tc.want
				if want == "" {
					want = DefaultHotkey
				}
				if got := ReadSavedHotkey(cx); got != want {
					t.Fatalf("失败/保存后的可读值 = %q，期望 %q", got, want)
				}
			})
		})
	}
}

// hotkeyViewHarness 的模拟宿主仅记录用户请求与暂停令牌，不执行全局键注册。
type hotkeyViewHarness struct {
	t        *testing.T
	app      *nsgotest.App
	surface  *nsgotest.Surface
	window   *desktop.Window
	scope    *core.Scope
	held     *core.Holder
	shown    *core.Signal[bool]
	section  *core.Signal[string]
	value    *core.Signal[string]
	status   *core.Signal[core.HotKeyState]
	notice   *core.Signal[string]
	busy     *core.Signal[bool]
	requests []string
	events   []string
	started  int
	ended    int
	back     int
	detached int
	closed   int
	reject   bool
}

// startHotkeyViewHarness 每个顶层用例只建一个 App，避免 Windows 绘制设备重复初始化。
func startHotkeyViewHarness(t *testing.T) *hotkeyViewHarness {
	t.Helper()
	h := &hotkeyViewHarness{t: t, requests: []string{}, events: []string{}}
	h.app = nsgotest.StartApp(t, func(scope *core.Scope) {
		h.scope = scope
		h.value = core.NewSignal(scope, DefaultHotkey)
		h.status = core.NewSignal(scope, core.HotKeyRegistered)
		h.notice = core.NewSignal(scope, "")
		h.busy = core.NewSignal(scope, false)
		h.section = core.NewSignal(scope, SectionGeneral)
		h.window = openSettingsTestContent(t, scope, func(view *core.Scope) core.Node {
			view.OnBackPress(func() bool { h.back++; return true })
			view.OnKeyWith("ctrl+d", core.KeyOptions{When: core.KeyAlways}, func() { h.detached++ })
			view.OnKeyWith("ctrl+q", core.KeyOptions{When: core.KeyAlways}, func() { h.closed++ })
			h.shown = core.NewSignal(view, true)
			h.held = core.NewHolder(view, Content(scope, Options{
				Section: h.section,
				Visible: h.shown.Get,
				Hotkey: HotkeyOptions{
					Value: h.value.Get, Status: h.status.Get, Notice: h.notice.Get, Busy: h.busy.Get,
					Change: func(key string) {
						h.requests = append(h.requests, key)
						h.events = append(h.events, "change:"+key)
					},
					BeginRecording: func() func() {
						if h.reject {
							return nil
						}
						h.started++
						h.events = append(h.events, "begin")
						return func() { h.ended++; h.events = append(h.events, "end") }
					},
				},
			}))
			return core.View{
				Style: core.Style{FlexGrow: 1, Direction: core.Column},
				Children: []core.Node{
					core.Show{
						When: h.shown.Get,
						Then: func(*core.Scope) core.Node { return h.held.Place() },
						Else: func(*core.Scope) core.Node {
							return core.Text{TestID: "hotkey-test-other-content", Content: "其他正文"}
						},
					},
					// 普通按钮点击不会转移焦点；隔离输入控件提供真实的原生失焦目标。
					core.Input{
						TestID: "hotkey-test-focus-target", Label: "失焦测试输入", Placeholder: "失焦测试",
						Style: core.Style{Position: core.Absolute, Left: core.Pt(16), Bottom: core.Pt(16),
							Width: core.Pt(160), Height: core.Pt(32)},
					},
				},
			}
		})
	}, testDesktopEnvironment())
	h.surface = settingsTestSurface(t, h.app)
	h.surface.Find("id:app-settings-hotkey")
	return h
}

func (h *hotkeyViewHarness) start() {
	h.t.Helper()
	h.surface.Press("id:app-settings-hotkey")
	if !h.surface.Find("id:app-settings-hotkey").Focused {
		h.t.Fatal("点击录入框未聚焦")
	}
	h.surface.Find("text:正在录入快捷键")
}

func (h *hotkeyViewHarness) requireIdle() {
	h.t.Helper()
	h.surface.Find("text:当前快捷键")
	if h.started != h.ended {
		h.t.Fatalf("录入令牌未归还：start=%d end=%d", h.started, h.ended)
	}
}

// TestHotkeyRecordingCommitsOnRelease 验证按键释放后才发请求、重复不提交与宿主快捷键隔离。
func TestHotkeyRecordingCommitsOnRelease(t *testing.T) {
	h := startHotkeyViewHarness(t)
	h.start()
	id := h.surface.Find("id:app-settings-hotkey").ID
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	h.surface.KeyDown("k") // 自动重复不能提交或重建节点。
	if len(h.requests) != 0 || h.started != 1 || h.ended != 0 {
		t.Fatalf("主键按住时已有提交：requests=%v start=%d end=%d", h.requests, h.started, h.ended)
	}
	h.app.Post(func() { h.busy.Set(true) })
	h.app.Settle()
	if current := h.surface.Find("id:app-settings-hotkey"); current.ID != id || !current.Focused || current.Props.Disabled {
		t.Fatal("按键预览或宿主 Busy 变化重建/禁用了录入节点或丢失焦点")
	}
	h.surface.KeyUp("ctrl") // 提前释放修饰键不改变候选，也不提交仍按住的主键。
	if len(h.requests) != 0 {
		t.Fatal("修饰键释放时提前提交")
	}
	h.surface.KeyUp("k")
	h.app.Post(func() { h.busy.Set(false) })
	h.app.Settle()
	h.requireIdle()
	if !slices.Equal(h.events, []string{"begin", "end", "change:ctrl+k"}) {
		t.Fatalf("录入/归还/提交顺序 = %v", h.events)
	}
	h.surface.Find("id:app-settings-hotkey >> text:Alt+Space") // 模拟宿主尚未确认，显示值不乐观改变。
	h.app.Post(func() { h.value.Set("ctrl+k") })
	h.app.Settle()
	h.surface.Find("id:app-settings-hotkey >> text:Ctrl+K")
	if h.surface.Find("id:app-settings-hotkey").ID != id {
		t.Fatal("宿主发布值时重建了录入控件")
	}

	for _, key := range []string{"ctrl+d", "ctrl+q"} {
		h.start()
		h.surface.Key(key)
		h.requireIdle()
	}
	if h.detached != 0 || h.closed != 0 {
		t.Fatalf("录入触发宿主动作：detach=%d close=%d", h.detached, h.closed)
	}
	h.surface.Key("ctrl+d")
	h.surface.Key("ctrl+q")
	if h.detached != 1 || h.closed != 1 {
		t.Fatal("录入结束后宿主快捷键未恢复")
	}
}

// TestHotkeyMaterialChangesKeepRecording 验证材质与高对比度只改局部叠色，
// 按住的候选输入、原控件焦点及录入令牌在样式更新期间保持不变。
func TestHotkeyMaterialChangesKeepRecording(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("材质报告模型仅在无头测试中设置，原生视觉需单独实机验证")
	}
	const title = "通用叠色测试"
	started, ended := 0, 0
	requests := []string{}
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		desktop.OpenWindow(scope, desktop.WindowOptions{Title: title, Width: Width, Height: Height}, Content(scope, Options{
			Section: core.NewSignal(scope, SectionGeneral),
			Hotkey: HotkeyOptions{
				Value:  func() string { return DefaultHotkey },
				Status: func() core.HotKeyState { return core.HotKeyRegistered },
				Change: func(key string) { requests = append(requests, key) },
				BeginRecording: func() func() {
					started++
					return func() { ended++ }
				},
			},
			PluginRecovery: PluginRecoveryOptions{
				Value:  func() time.Duration { return DefaultPluginRecovery },
				Change: func(time.Duration) {},
			},
		}))
	}, testDesktopEnvironment())
	surface := app.Surface("title:" + title)
	surface.Press("id:app-settings-hotkey")
	surface.KeyDown("ctrl")
	surface.KeyDown("k")
	controlID := surface.Find("id:app-settings-hotkey").ID
	rootID := surface.Find("id:app-settings").ID
	basicID := surface.Find("id:app-settings-general-basic").ID
	colors := settingsColorsFor(false)
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
		contrast bool
	}{
		{name: "无材质"},
		{name: "实际云母", material: desktop.WindowMaterialMica},
		{name: "高对比", material: desktop.WindowMaterialMica, contrast: true},
		{name: "实际亚克力", material: desktop.WindowMaterialAcrylic},
		{name: "回到实色"},
	} {
		// 这些场景连续持有同一次录入。无头 Post 由 Settle 的调用者执行，
		// 所以图操作留在建图的父 goroutine；子用例只断言已读取的视图快照。
		app.SetWindowEnvironment(title, func(env *core.Environment) {
			env.WindowMaterial, env.IncreaseContrast = tc.material, tc.contrast
		})
		control := surface.Find("id:app-settings-hotkey")
		surface.Find("id:app-settings-hotkey >> text:Ctrl+K")
		basic, root := surface.Find("id:app-settings-general-basic"), surface.Find("id:app-settings")
		t.Run(tc.name, func(t *testing.T) {
			if control.ID != controlID || !control.Focused || control.Style.Opacity != 1 ||
				started != 1 || ended != 0 || len(requests) != 0 {
				t.Fatalf("材质切换改变了录入节点/焦点/令牌：start=%d end=%d requests=%v", started, ended, requests)
			}
			card := colors.card
			_, _, _, alpha := control.Style.Background.Components()
			overlay := tc.material != desktop.WindowMaterialNone && !tc.contrast
			if overlay {
				card, _ = settingsMaterialTestColors(false)
			}
			translucent := alpha > 0 && alpha < 1
			if overlay != translucent || !overlay && control.Style.Background != colors.selected {
				t.Fatalf("录入状态底色 = %#x，叠色应启用 %v", control.Style.Background, overlay)
			}
			if basic.ID != basicID || basic.Style.Background != card || root.ID != rootID {
				t.Fatal("材质切换重挂通用正文或没有更新基础卡片")
			}
			if control.Style.BorderWidth != 2 || control.Style.BorderColor != colors.text {
				t.Fatal("录入状态丢失可读的实色边框")
			}
		})
	}
	surface.KeyUp("ctrl")
	surface.KeyUp("k")
	if !slices.Equal(requests, []string{"ctrl+k"}) || started != 1 || ended != 1 {
		t.Fatalf("材质切换后释放候选未正常提交/清理：requests=%v start=%d end=%d", requests, started, ended)
	}

	// 通用页的菜单与恢复期下拉也在展开期间原位更新，不重建选项。
	surface.Press("id:app-settings-hotkey-quick")
	menuID := surface.Find("role:menu").ID
	itemID := surface.Find("id:app-settings-hotkey-reset").ID
	app.SetWindowEnvironment(title, func(env *core.Environment) {
		env.WindowMaterial, env.IncreaseContrast = desktop.WindowMaterialMica, false
	})
	menu := surface.Find("role:menu")
	if menu.ID != menuID || menu.Style.Background != colors.background.Faded(0.96) ||
		surface.Find("id:app-settings-hotkey-reset").ID != itemID {
		t.Fatal("通用快捷菜单未在原展开层上更新叠色")
	}
	surface.Key("escape")
	surface.Focus("id:app-settings-plugin-recovery")
	surface.Key("down")
	optionID := surface.Find("role:option /^5 分钟$/").ID
	app.SetWindowEnvironment(title, func(env *core.Environment) { env.IncreaseContrast = true })
	option := surface.Find("role:option /^5 分钟$/")
	if option.ID != optionID || !option.Props.Selected || option.Style.Opacity != 1 ||
		surface.Find("id:app-settings-plugin-recovery").Style.Background != colors.control {
		t.Fatal("高对比度回退重挂恢复期下拉或未恢复实色")
	}
	surface.Key("escape")
}

// TestHotkeyRecordingPhysicalRelease 同名的主 Enter 与小键盘 Enter 不能相互结束录入。
func TestHotkeyRecordingPhysicalRelease(t *testing.T) {
	var requests []string
	started, ended := 0, 0
	// NSGo 0.5.0 的物理键步骤属于 App，不属于多窗口 Surface；用独立根正文测试真实事件。
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return generalSettingsPage(cx, Options{Hotkey: HotkeyOptions{
			Value:  func() string { return DefaultHotkey },
			Status: func() core.HotKeyState { return core.HotKeyRegistered },
			Change: func(key string) { requests = append(requests, key) },
			BeginRecording: func() func() {
				started++
				return func() { ended++ }
			},
		}}, settingsColorsFor(false))
	}, testDesktopEnvironment(), nsgotest.Size(800, 556))
	app.Press("id:app-settings-hotkey")
	app.KeyDown("ctrl")
	app.KeyCodeDown("Enter")
	app.KeyCodeDown("NumpadEnter")
	app.KeyCodeUp("NumpadEnter")
	if len(requests) != 0 || started != 1 || ended != 0 {
		t.Fatalf("另一物理键释放提前提交：requests=%v start=%d end=%d", requests, started, ended)
	}
	app.KeyUp("ctrl") // 修饰键可以先释放，不能靠 KeyUp.Modifiers 是否为空判断。
	app.KeyCodeUp("Enter")
	app.Find("text:当前快捷键")
	if !slices.Equal(requests, []string{"ctrl+enter"}) || started != ended {
		t.Fatalf("候选物理主键释放后提交 = %v，令牌 %d/%d", requests, started, ended)
	}
}

// TestHotkeyRecordingCancelAndInvalid 确认 Esc 仅取消，裸键/仅修饰键不提交，Tab可继续导航。
func TestHotkeyRecordingCancelAndInvalid(t *testing.T) {
	h := startHotkeyViewHarness(t)
	h.start()
	h.surface.Key("ctrl")
	h.surface.Key("a")
	h.surface.Find("text:" + hotkeyInvalidMessage)
	if nsgotest.Target() == "" {
		// Windows 原生测试驱动也没有 Insert 名称；无头事件另验证该输入被拒绝。
		h.surface.KeyDown("ctrl")
		h.surface.KeyDown("insert")
		h.surface.KeyUp("insert")
		h.surface.KeyUp("ctrl")
	}
	if len(h.requests) != 0 {
		t.Fatal("仅修饰、裸普通键或不支持的组合提交了配置")
	}
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	h.surface.Key("escape")
	h.surface.KeyUp("k")
	h.surface.KeyUp("ctrl")
	h.requireIdle()
	if len(h.requests) != 0 {
		t.Fatal("Esc取消后主键释放仍提交候选")
	}
	if h.back != 0 {
		t.Fatal("取消录入的 Esc 返回了宿主搜索")
	}
	h.surface.Key("escape")
	if h.back != 1 {
		t.Fatal("非录入 Esc 未继续交给宿主")
	}
	h.start()
	h.surface.Key("tab")
	h.requireIdle()
	if h.surface.Find("id:app-settings-hotkey").Focused {
		t.Fatal("Tab取消后未继续焦点导航")
	}
	h.start()
	h.surface.Key("shift+tab")
	h.requireIdle()
	if h.surface.Find("id:app-settings-hotkey").Focused {
		t.Fatal("Shift+Tab取消后未继续反向焦点导航")
	}
	h.surface.Focus("id:app-settings-hotkey")
	h.surface.Key("enter") // 键盘也可开始录入，释放 Enter 不会当作候选提交。
	h.surface.Find("text:正在录入快捷键")
	h.surface.Key("f8")
	h.requireIdle()
	if !slices.Equal(h.requests, []string{"f8"}) {
		t.Fatalf("独立功能键请求 = %v", h.requests)
	}
}

// TestHotkeyRecordingLifecycleCancel 覆盖失焦、隐藏、Holder返回与离页/重建/销毁的令牌清理。
func TestHotkeyRecordingLifecycleCancel(t *testing.T) {
	h := startHotkeyViewHarness(t)
	h.start()
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	// 不用持 Ctrl 时的 Tab 导航或普通按钮点击冒充失焦，先确认原生输入已取得焦点。
	h.surface.Press("id:hotkey-test-focus-target")
	if !h.surface.Find("id:hotkey-test-focus-target").Focused || h.started != h.ended {
		t.Fatal("原生输入未取得焦点或录入令牌未在主键释放前归还")
	}
	h.surface.KeyUp("k")
	h.surface.KeyUp("ctrl")
	h.requireIdle()
	if len(h.requests) != 0 {
		t.Fatalf("点击取消后仍提交候选：%v", h.requests)
	}

	h.start()
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	h.app.Post(h.window.Hide)
	h.app.Settle()
	if h.started != h.ended {
		t.Fatal("隐藏窗口未归还录入令牌")
	}
	h.app.Post(h.window.Show)
	h.app.Settle()
	h.surface.KeyUp("k")
	h.surface.KeyUp("ctrl")
	h.requireIdle()
	if len(h.requests) != 0 {
		t.Fatalf("隐藏取消后仍提交候选：%v", h.requests)
	}

	h.start()
	h.surface.KeyDown("ctrl")
	h.surface.KeyDown("k")
	h.app.Post(func() { h.shown.Set(false) })
	h.app.Settle()
	h.surface.WaitForGone("id:app-settings-hotkey", time.Second)
	if h.started != h.ended {
		t.Fatal("Holder离开未归还录入令牌")
	}
	h.app.Post(func() { h.shown.Set(true) })
	h.app.Settle()
	h.surface.KeyUp("k")
	h.surface.KeyUp("ctrl")
	h.requireIdle()

	h.start()
	h.surface.Press("id:app-settings-nav-appearance")
	h.surface.Find("id:app-settings-theme")
	if h.started != h.ended {
		t.Fatal("离开通用分组未归还录入令牌")
	}
	h.surface.Press("id:app-settings-nav-general")
	h.requireIdle()

	h.start()
	h.app.Post(func() { h.scope.SetAppearance(core.AppearanceDark) })
	h.app.Settle()
	h.requireIdle()
	h.start()
	h.app.Post(h.held.Dispose)
	h.app.Settle()
	h.surface.WaitForGone("id:app-settings-hotkey", time.Second)
	if h.started != h.ended || len(h.requests) != 0 {
		t.Fatalf("销毁未清理或取消导致提交：start=%d end=%d requests=%v", h.started, h.ended, h.requests)
	}
}

// TestHotkeyRecordingInactiveCancel 单独模拟窗口非活动后释放主键，避免把无头 Blur 当作状态变化。
func TestHotkeyRecordingInactiveCancel(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口 Lifecycle 注入只支持无头；原生失焦需实际窗口操作验证")
	}
	h := startHotkeyViewHarness(t)
	for _, state := range []core.Lifecycle{core.LifecycleInactive, core.LifecycleBackground} {
		h.start()
		h.surface.KeyDown("ctrl")
		h.surface.KeyDown("k")
		h.app.SetEnvironment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, Lifecycle: state})
		if h.started != h.ended {
			t.Fatalf("Lifecycle=%v 未归还令牌：start=%d end=%d", state, h.started, h.ended)
		}
		h.surface.BlurWindow() // 这里只释放 held keys，窗口状态已在此前明确改为非活动。
		h.app.SetEnvironment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, Lifecycle: core.LifecycleActive})
		h.requireIdle()
	}
	if len(h.requests) != 0 {
		t.Fatalf("窗口非活动后的主键释放仍提交：%v", h.requests)
	}
}

// TestHotkeyPresetAndHostFeedback 验证预设只发请求，Busy阻止重入，冲突与失败值来自宿主。
func TestHotkeyPresetAndHostFeedback(t *testing.T) {
	h := startHotkeyViewHarness(t)
	for _, testID := range []string{
		"app-settings-hotkey-ctrl-space", "app-settings-hotkey-alt-space", "app-settings-hotkey-reset",
	} {
		h.surface.Press("id:app-settings-hotkey-quick")
		h.surface.Press("id:" + testID)
	}
	if !slices.Equal(h.requests, []string{"ctrl+space", DefaultHotkey, DefaultHotkey}) || h.started != 0 {
		t.Fatalf("预设动作 = %v，录入次数 = %d", h.requests, h.started)
	}
	h.app.Post(func() {
		h.value.Set("ctrl+space")
		h.status.Set(core.HotKeyTaken)
		h.notice.Set("快捷键设置失败，请选择其他组合")
	})
	h.app.Settle()
	h.surface.Find("text:Ctrl+Space 已被占用")
	h.surface.Find("text:快捷键设置失败")
	h.surface.Find("id:app-settings-hotkey >> text:Ctrl+Space")

	h.app.Post(func() { h.busy.Set(true) })
	h.app.Settle()
	if !h.surface.Find("id:app-settings-hotkey").Props.Disabled {
		t.Fatal("事务忙碌未禁用录入入口")
	}
	h.surface.Find("text:正在更新快捷键")
	before := len(h.requests)
	if nsgotest.Target() == "" {
		// 原生模式不支持直接报告事件；无头模式另验证禁用不能越过动作边界。
		h.surface.Report(nsgotest.Event{Kind: nsgotest.EventPress, ID: h.surface.Find("id:app-settings-hotkey").ID})
		h.surface.Report(nsgotest.Event{Kind: nsgotest.EventPress, ID: h.surface.Find("id:app-settings-hotkey-quick").ID})
	}
	if len(h.requests) != before || h.started != 0 || h.surface.Exists("id:app-settings-hotkey-ctrl-space") {
		t.Fatal("忙碌状态仍允许录入或打开预设")
	}
	h.app.Post(func() {
		h.busy.Set(false)
		h.notice.Set("")
		h.status.Set(core.HotKeyRegistered)
		h.reject = true
	})
	h.app.Settle()
	h.surface.Press("id:app-settings-hotkey")
	h.surface.Find("text:快捷键录入暂不可用")
	if h.started != 0 || h.ended != 0 {
		t.Fatal("宿主拒绝录入仍获得了令牌")
	}
}

// TestHotkeySettingsWithoutHost 保留可发现的通用设置，但不假装已配置全局注册依赖。
func TestHotkeySettingsWithoutHost(t *testing.T) {
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		openSettingsTestContent(t, scope, Content(scope))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	surface.Find("id:app-settings-theme") // 原有默认外观分组不改变。
	surface.Press("id:app-settings-nav-general")
	surface.Find("text:快捷键设置不可用")
	if !surface.Find("id:app-settings-hotkey").Props.Disabled {
		t.Fatal("未配置宿主时仍允许录入")
	}
}
