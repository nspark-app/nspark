package app

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// TestInitialWindowMaterial 约束创建时的合成准备，不把它误当作用户的默认材质。
func TestInitialWindowMaterial(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("创建配置与命令记录仅在无头模式断言")
	}
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
	}{
		{name: "默认", material: desktop.WindowMaterialNone},
		{name: "云母", material: desktop.WindowMaterialMica},
		{name: "亚克力", material: desktop.WindowMaterialAcrylic},
		{name: "云母alt", material: desktop.WindowMaterialTabbed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var panel *mainPanel
			app := nsgotest.StartApp(t, func(cx *core.Scope) {
				if err := settingsview.SaveWindowMaterial(cx, tc.material); err != nil {
					t.Fatal(err)
				}
				panel = openLauncherPanel(cx, func(*core.Scope) core.Node {
					return core.Text{Content: "隐藏初始化"}
				})
				desktop.SetMainWindow(cx, panel.Window)
			}, testDesktopEnvironment())
			surface := windowSurfaces(app)[0]
			config := surface.Config()
			initial := tc.material
			if initial == desktop.WindowMaterialNone {
				initial = desktop.WindowMaterialMica
			}
			if !config.Hidden || config.Material != initial || config.Transparent || config.NoShadow {
				t.Fatalf("Windows 窗口应隐藏完成合成准备并保留原生外壳：%+v", config)
			}
			assertMaterialCommands(t, app.Window, tc.material, false)
			for _, request := range app.Window {
				if request.Action == nsgotest.WindowShow || request.Action == nsgotest.WindowOrderFront {
					t.Fatalf("初始化材质不应提前显示窗口：%+v", request)
				}
			}
		})
	}
}

// TestWindowMaterialRestoresBeforeFirstFocus 走正式启动与设置分离入口，
// 约束同一初始化批次中的命令顺序：用户材质必须先于任何首次显示/聚焦。
func TestWindowMaterialRestoresBeforeFirstFocus(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("首批窗口命令顺序仅在无头模式断言，原生材质另有专项回归")
	}
	for _, tc := range []struct {
		name string
		open func(*core.Scope) *desktop.Window
	}{
		{
			name: "正式启动器创建与聚焦",
			open: func(cx *core.Scope) *desktop.Window {
				host := &launcherHost{
					app: New(nil, noApplications, nil, nil, nil), cx: cx,
					index: func() *search.Index { return search.NewIndex(nil) },
					brand: core.MustParseSVG(brandSVG),
				}
				host.current = host.newLauncher()
				host.focus()
				return host.current.panel.Window
			},
		},
		{
			name: "独立设置首次显示",
			open: func(cx *core.Scope) *desktop.Window {
				session := newSettingsSession(cx, settingsview.Options{}, nil)
				openDetachedSettings(cx, core.MustParseSVG(brandSVG), session)
				return session.window
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := nsgotest.StartApp(t, func(cx *core.Scope) {
				desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
				// App.Window 只公开主窗口记录；登记发生在同一批次，不改变显示顺序。
				desktop.SetMainWindow(cx, tc.open(cx))
			}, testDesktopEnvironment())
			app.Settle()
			materialApplied, focused := false, false
			for _, request := range app.Window {
				switch request.Action {
				case nsgotest.WindowSetMaterial:
					materialApplied = request.Material == desktop.WindowMaterialNone
				case nsgotest.WindowShow, nsgotest.WindowOrderFront:
					if !materialApplied {
						t.Fatalf("首次显示先于恢复用户默认材质：%+v", app.Window)
					}
					focused = true
				}
			}
			if !focused {
				t.Fatal("正式入口未发出首次显示请求")
			}
		})
	}
}

// TestWindowMaterialUpdatesStablePluginBody 验证同应用保存同步至原窗口，
// 实际底材变化只改背景，不清空原生输入、不重挂会话；分离后始终保持有框。
func TestWindowMaterialUpdatesStablePluginBody(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("模拟底材报告与命令记录仅在无头模式断言")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", AutoFocus: true})
	h.app.WaitUntil(time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "材质变化保留输入")
	id := surface.Find("id:fake-plugin").ID
	windowID := surface.Config().ID
	for _, detached := range []bool{false, true} {
		if detached {
			h.detachWindow(t, surface, false)
		}
		for _, material := range []desktop.WindowMaterial{
			desktop.WindowMaterialMica, desktop.WindowMaterialAcrylic,
			desktop.WindowMaterialTabbed, desktop.WindowMaterialNone,
		} {
			marker := len(h.app.Window)
			var saveErr error
			h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, material) })
			h.app.Settle()
			if saveErr != nil {
				t.Fatal(saveErr)
			}
			assertMaterialChangeOnly(t, h.app.Window[marker:], material)
			// Headless 不执行 DWM；报告实际底材时，窗口装饰始终不随选择变化。
			h.app.SetWindowEnvironment("", func(env *core.Environment) {
				env.WindowMaterial = material
			})
			if !detached {
				root, card := surface.Find("id:launcher-surface").Bounds(), surface.Find("id:launcher-panel").Bounds()
				if card != root || desktop.Transparent(h.host.current.panel.view) {
					t.Fatalf("Windows 正文应铺满原有客户区：root=%+v card=%+v", root, card)
				}
				// 所选材质不可用时仅回退卡片背景，不切换透明窗口或引入留白。
				if material != desktop.WindowMaterialNone {
					h.app.SetWindowEnvironment("", func(env *core.Environment) {
						env.WindowMaterial = desktop.WindowMaterialNone
					})
					card = surface.Find("id:launcher-panel").Bounds()
					if card != root || desktop.Transparent(h.host.current.panel.view) ||
						surface.Find("id:launcher-panel").Style.Background != core.RGB(0xFCFCFC) {
						t.Fatal("材质不可用时未保留满客户区正文并恢复中性底色")
					}
					h.app.SetWindowEnvironment("", func(env *core.Environment) {
						env.WindowMaterial = material
					})
				}
			}
			background := core.Transparent
			if material == desktop.WindowMaterialNone {
				background = core.RGB(0xFCFCFC)
			}
			if got := surface.Find("id:launcher-panel").Style.Background; got != background {
				t.Fatalf("材质 %v 的卡片背景 = %#x，期望 %#x", material, got, background)
			}
			if detached {
				headerBackground := background
				if material == desktop.WindowMaterialAcrylic {
					headerBackground = core.RGB(0xFCFCFC).Faded(0.72)
				}
				if got := surface.Find("id:plugin-detached-header").Style.Background; got != headerBackground {
					t.Fatalf("独立头栏背景 = %#x，期望 %#x", got, headerBackground)
				}
			}
			field := surface.Find("id:fake-plugin")
			if field.ID != id || field.Text != "材质变化保留输入" || !field.Focused || surface.Config().ID != windowID {
				t.Fatal("材质变化替换了窗口、重挂了插件正文或清空输入")
			}
			requireNotClosed(t, session)
		}
	}
	h.app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowMaterial = desktop.WindowMaterialNone })
	if got := surface.Find("id:launcher-panel").Style.Background; got != core.RGB(0xFCFCFC) {
		t.Fatal("系统材质不可用时未恢复中性实色背景")
	}
}

// TestForcedAppearanceMaterialOverlayUsesOneLayer 验证强制主题只在卡片绘制一层，
// 材质变化仍保留同一插件输入与会话；这里不声称原生外观已同步。
func TestForcedAppearanceMaterialOverlayUsesOneLayer(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("本测试显式模拟原生材质及高对比度报告")
	}
	h := startDetachHarness(t)
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", AutoFocus: true})
	h.app.WaitUntil(time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "叠层保留输入")
	inputID := surface.Find("id:fake-plugin").ID
	h.detachWindow(t, surface, false)

	for _, theme := range []struct {
		name       string
		appearance core.Appearance
		background core.Color
	}{
		{name: "强制深色", appearance: core.AppearanceDark, background: core.RGB(0x202020)},
		{name: "强制浅色", appearance: core.AppearanceLight, background: core.RGB(0xFCFCFC)},
	} {
		// 同一插件连续切换主题与材质，图操作及 Surface 查询留在建图的父 goroutine。
		h.app.Post(func() { h.host.cx.SetAppearance(theme.appearance) })
		h.app.Settle()
		for _, tc := range []struct {
			name     string
			material desktop.WindowMaterial
		}{
			{name: "云母", material: desktop.WindowMaterialMica},
			{name: "亚克力", material: desktop.WindowMaterialAcrylic},
			{name: "云母Alt", material: desktop.WindowMaterialTabbed},
		} {
			var saveErr error
			h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, tc.material) })
			h.app.Settle()
			if saveErr != nil {
				t.Fatal(saveErr)
			}
			h.app.SetWindowEnvironment("", func(env *core.Environment) { env.WindowMaterial = tc.material })
			background := surface.Find("id:launcher-panel").Style.Background
			root := surface.Find("id:launcher-surface").Style.Background
			header := surface.Find("id:plugin-detached-header").Style.Background
			input := *surface.Find("id:fake-plugin")
			t.Run(theme.name+"/"+tc.name, func(t *testing.T) {
				if background != theme.background.Faded(0.72) {
					t.Fatalf("应用卡片叠层 = %#x", background)
				}
				if root&0xFF != 0 || header&0xFF != 0 {
					t.Fatalf("正文或头栏重复绘制了主题叠层：%#x/%#x", root, header)
				}
				if input.ID != inputID || input.Text != "叠层保留输入" {
					t.Fatalf("主题或材质变化重挂了插件输入：ID=%d，原 ID=%d，文本=%q", input.ID, inputID, input.Text)
				}
				requireNotClosed(t, session)
			})
		}
	}
	h.app.SetWindowEnvironment("", func(env *core.Environment) { env.IncreaseContrast = true })
	if got := surface.Find("id:launcher-panel").Style.Background; got != core.RGB(0xFCFCFC) {
		t.Fatal("高对比度仍使用半透明主题叠层")
	}
}

func TestWindowMaterialSwitchKeepsLauncherGeometry(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("窗口命令与材质报告仅在无头模式断言")
	}
	h := startDetachHarness(t)
	surface := windowSurfaces(h.app)[0]
	initial := surface.Find("id:launcher-panel").Bounds()
	if initial.Origin != (core.Point{}) || initial.Size.Width <= 0 || initial.Size.Height <= 0 {
		t.Fatalf("启动器初始卡片尺寸无效：%+v", initial)
	}
	windowID := surface.Config().ID
	var initiallyTransparent bool
	h.app.Post(func() { initiallyTransparent = desktop.Transparent(h.host.current.panel.view) })
	h.app.Settle()
	if initiallyTransparent {
		t.Fatal("Windows 启动器初始状态应使用原生外壳")
	}

	for _, material := range []desktop.WindowMaterial{
		desktop.WindowMaterialMica, desktop.WindowMaterialAcrylic,
		desktop.WindowMaterialTabbed, desktop.WindowMaterialNone,
	} {
		marker := len(h.app.Window)
		var saveErr error
		h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, material) })
		h.app.Settle()
		if saveErr != nil {
			t.Fatal(saveErr)
		}
		h.app.SetWindowEnvironment("", func(env *core.Environment) {
			env.WindowMaterial = material
		})
		h.app.Settle()

		card := surface.Find("id:launcher-panel").Bounds()
		if card.Origin != initial.Origin || card.Size != initial.Size || desktop.Transparent(h.host.current.panel.view) || surface.Config().ID != windowID {
			t.Fatalf("材质 %v 改变了启动器窗口/卡片：ID=%d（初始 %d），卡片=%+v（初始 %+v），透明=%v",
				material, surface.Config().ID, windowID, card, initial, desktop.Transparent(h.host.current.panel.view))
		}
		assertMaterialChangeOnly(t, h.app.Window[marker:], material)
	}
}

// TestWindowMaterialUpdatesAllLiveWindows 验证材质只同步底材；Windows 启动器与独立窗
// 始终使用原生外壳，所有存活窗口都保留原有正文模式。
func TestWindowMaterialUpdatesAllLiveWindows(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("透明状态模拟仅在无头模式断言")
	}
	h := startDetachHarness(t)
	_, detached := h.openPlugin(t, core.Text{TestID: "fake-plugin", Content: "独立正文"})
	h.detach(t, detached)
	h.app.Post(h.host.focus)
	h.app.Settle()
	var search *nsgotest.Surface
	for _, surface := range windowSurfaces(h.app) {
		if surface.Exists("id:launcher-query") {
			search = surface
		}
	}
	if search == nil {
		t.Fatal("主动唤起后缺少搜索窗口")
	}
	for _, material := range []desktop.WindowMaterial{desktop.WindowMaterialMica, desktop.WindowMaterialNone} {
		var saveErr error
		h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, material) })
		h.app.Settle()
		if saveErr != nil {
			t.Fatal(saveErr)
		}
		var searchTransparent, detachedTransparent bool
		h.app.Post(func() {
			searchTransparent = desktop.Transparent(h.host.current.panel.view)
			for _, inst := range h.host.live {
				if inst.panel.Detached() {
					detachedTransparent = desktop.Transparent(inst.panel.view)
				}
			}
		})
		h.app.Settle()
		if searchTransparent || detachedTransparent {
			t.Fatalf("Windows 启动器与独立窗都应保持原生外壳：材质=%v，启动器透明=%v，独立窗口透明=%v", material, searchTransparent, detachedTransparent)
		}
		if !search.Exists("id:launcher-query") || !detached.Exists("id:fake-plugin") {
			t.Fatal("材质选择改变了存活窗口的正文模式")
		}
	}
}

// TestNativeWindowMaterialSwitchesWithoutRemount 验证实际 Windows 底材、透明状态与窗口几何，
// 从默认窗口动态切换三种 NSGo 材质，再分离；所有切换都保留原输入和会话。
func TestNativeWindowMaterialSwitchesWithoutRemount(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 11 原生材质窗口")
	}
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	session, surface := h.openPlugin(t, core.Input{TestID: "fake-plugin", AutoFocus: true})
	inst := h.host.current
	h.app.WaitUntil(2*time.Second, func() bool { return surface.Find("id:fake-plugin").Focused })
	surface.Type("id:fake-plugin", "原生材质保持输入")
	inputID := surface.Find("id:fake-plugin").ID
	windowID := surface.Config().ID
	type windowSnapshot struct {
		id                 uint32
		frame              core.WindowFrame
		client             core.Size
		material           desktop.WindowMaterial
		transparent        bool
		visible, minimized bool
		ratio              float32
		native             desktop.NativeHandle
		nativeOK           bool
	}
	read := func() windowSnapshot {
		var snapshot windowSnapshot
		h.app.Post(func() {
			env := inst.panel.view.Env()
			snapshot.client = env.Window()
			snapshot.material = env.WindowMaterial()
			snapshot.transparent = desktop.Transparent(inst.panel.view)
			snapshot.minimized = env.Minimized()
			snapshot.ratio = env.PixelRatio()
			snapshot.native, snapshot.nativeOK = desktop.NativeWindow(inst.panel.view)
		})
		h.app.Settle()
		state := surface.WindowState()
		snapshot.frame, snapshot.visible = state.Frame, state.Visible
		snapshot.id = surface.Config().ID
		return snapshot
	}
	waitStable := func(want desktop.WindowMaterial, wantTransparent bool) windowSnapshot {
		var got, last windowSnapshot
		stable := 0
		surface.WaitUntil(3*time.Second, func() bool {
			got = read()
			ready := got.visible && !got.minimized && got.frame.Move &&
				got.frame.Width > 0 && got.frame.Height > 0 &&
				got.client.Width > 0 && got.client.Height > 0 && got.ratio > 0 &&
				got.material == want && got.transparent == wantTransparent &&
				got.nativeOK && got.native.Kind == desktop.NativeHandleWin32 && got.native.Handle != 0
			if !ready {
				stable = 0
				return false
			}
			if stable > 0 && got.frame == last.frame && got.client == last.client && got.ratio == last.ratio && got.native == last.native {
				stable++
			} else {
				stable = 1
			}
			last = got
			return stable >= 3
		})
		return got
	}
	initial := waitStable(desktop.WindowMaterialNone, false)
	if initial.id != windowID {
		t.Fatalf("默认首次显示窗口 ID=%d，期望 %d：%+v", initial.id, windowID, initial)
	}
	for _, detached := range []bool{false, true} {
		if detached {
			h.detachWindow(t, surface, false)
		}
		baseline := waitStable(desktop.WindowMaterialNone, false)
		for _, tc := range []struct {
			name     string
			material desktop.WindowMaterial
		}{
			{name: "mica", material: desktop.WindowMaterialMica},
			{name: "acrylic", material: desktop.WindowMaterialAcrylic},
			{name: "mica-alt", material: desktop.WindowMaterialTabbed},
			{name: "default", material: desktop.WindowMaterialNone},
		} {
			var saveErr error
			h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, tc.material) })
			h.app.Settle()
			if saveErr != nil {
				t.Fatal(saveErr)
			}
			got := waitStable(tc.material, false)
			near := func(a, b core.Points) bool { return absPoints(a, b) <= 1 }
			if got.id != baseline.id || got.native != baseline.native || got.ratio != baseline.ratio ||
				!near(got.frame.X, baseline.frame.X) || !near(got.frame.Y, baseline.frame.Y) ||
				!near(got.frame.Width, baseline.frame.Width) || !near(got.frame.Height, baseline.frame.Height) ||
				!near(got.client.Width, baseline.client.Width) || !near(got.client.Height, baseline.client.Height) {
				t.Fatalf("材质 %v 改变原生窗口或几何：before=%+v after=%+v", tc.material, baseline, got)
			}
			if input := surface.Find("id:fake-plugin"); input.ID != inputID || input.Text != "原生材质保持输入" || !input.Focused {
				t.Fatal("实际材质切换重挂了插件正文或清空输入")
			}
			requireNotClosed(t, session)
			prefix := "embedded-"
			if detached {
				prefix = "detached-"
			}
			surface.Screenshot("material/" + prefix + tc.name)
		}
	}
	surface.Key("Escape")
	h.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(h.app)) == 0 })
	requireSessionClosed(t, session)
}

// 假正文在右缘及底缘放置纯色标记，不读取或执行真实插件包。
func checkEmbeddedMaterial(t *testing.T, disconnected bool) {
	t.Helper()
	// 共用同一窗口验证动态切换，避免把多个原生应用的退出/启动叠在同一进程内。
	h := startDetachHarness(t, nsgotest.Environment(core.Environment{ReduceMotion: true}))
	session, surface := h.openPlugin(t, materialEdgeBody())
	inst := h.host.current
	h.app.WaitUntil(2*time.Second, func() bool { return surface.Find("id:material-input").Focused })
	surface.Type("id:material-input", "尺寸切换保留输入")
	inputID := surface.Find("id:material-input").ID
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
		fallback bool
	}{
		{name: "mica", material: desktop.WindowMaterialMica},
		{name: "acrylic", material: desktop.WindowMaterialAcrylic},
		{name: "mica-alt", material: desktop.WindowMaterialTabbed},
		{name: "framed-fallback", material: desktop.WindowMaterialMica, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var saveErr error
			h.app.Post(func() { saveErr = settingsview.SaveWindowMaterial(h.host.cx, tc.material) })
			h.app.Settle()
			if saveErr != nil {
				t.Fatal(saveErr)
			}
			if tc.fallback {
				// 只移除底材、保留保存值和 framed 状态，不声称触发 DWM 拒绝路径。
				h.app.Post(func() { desktop.SetWindowMaterial(inst.panel.view, desktop.WindowMaterialNone) })
			}
			var client, lastClient core.Size
			var frame, lastFrame core.WindowFrame
			var ratio float32
			stable := 0
			h.app.WaitUntil(3*time.Second, func() bool {
				var material desktop.WindowMaterial
				var transparent bool
				h.app.Post(func() {
					client = inst.panel.view.Env().Window()
					frame = desktop.Frame(inst.panel.view)
					ratio = inst.panel.view.Env().PixelRatio()
					material = inst.panel.view.Env().WindowMaterial()
					transparent = desktop.Transparent(inst.panel.view)
				})
				h.app.Settle()
				want := tc.material
				if tc.fallback {
					want = desktop.WindowMaterialNone
				}
				ready := !transparent && material == want && client.Width > 0 && client.Height > 0 && ratio > 0
				if !ready {
					stable = 0
					return false
				}
				if frame == lastFrame && client == lastClient {
					stable++
				} else {
					lastFrame, lastClient, stable = frame, client, 0
				}
				return stable >= 3
			})
			panel := surface.Find("id:launcher-panel")
			if len(panel.Children) != 2 {
				t.Fatalf("内嵌卡片子节点数 = %d，期望头栏和正文", len(panel.Children))
			}
			card, body := panel.Bounds(), panel.Children[1].Bounds()
			pixels := surface.Capture()
			t.Logf("外框=%+v，客户区=%+v，卡片=%+v，正文=%+v，DPI 比例=%v，截图=%v",
				frame, client, card, body, ratio, pixels.Bounds().Size())
			// 截图以客户区为原点；使用窗口自己的 DPI 比例把 pt 换成像素。
			if math.Abs(float64(pixels.Bounds().Dx())-float64(client.Width)*float64(ratio)) > 1 ||
				math.Abs(float64(pixels.Bounds().Dy())-float64(client.Height)*float64(ratio)) > 1 {
				t.Fatal("截图与客户区不是相同坐标口径")
			}
			t.Run("pixels", func(test *testing.T) {
				checkMaterialMarkers(test, surface, pixels, ratio, "client-"+tc.name, disconnected)
			})
			insideX := card.Origin.X >= -1 && card.Origin.X+card.Size.Width <= client.Width+1
			insideY := card.Origin.Y >= -1 && card.Origin.Y+card.Size.Height <= client.Height+1
			if !insideX || !insideY || body.Size.Height < pluginBodyHeight-1 {
				t.Error("内嵌卡片或固定正文未完整落在实际客户区")
			}
			if input := surface.Find("id:material-input"); input.ID != inputID || input.Text != "尺寸切换保留输入" {
				t.Fatal("尺寸适配重挂了正文或清空输入")
			}
			requireNotClosed(t, session)
		})
	}
}

func checkMaterialMarkers(test *testing.T, surface *nsgotest.Surface, pixels image.Image, ratio float32,
	name string, disconnected bool,
) {
	test.Helper()
	if disconnected {
		test.Skip("Windows 会话已断开，截图可能保留旧帧，需在已连接桌面验收边缘像素")
	}
	surface.Screenshot("material/" + name)
	for _, marker := range []struct {
		id    string
		color color.NRGBA
	}{
		{id: "material-right-edge", color: color.NRGBA{G: 0xB0, B: 0x50, A: 0xFF}},
		{id: "material-bottom-edge", color: color.NRGBA{R: 0xD0, B: 0xD0, A: 0xFF}},
	} {
		bounds := surface.FindMounted("id:" + marker.id).Bounds()
		minimum := max(1, int(float64(bounds.Size.Width*bounds.Size.Height)*float64(ratio*ratio)/2))
		count := countMaterialMarkerPixels(pixels, marker.color, bounds, ratio)
		if count < minimum {
			test.Errorf("%s 边缘像素=%d，至少=%d，布局=%+v，DPI 比例=%v", marker.id, count, minimum, bounds, ratio)
		}
	}
}

// 只统计当前布局覆盖的像素，防止窗口放大后旧帧中的同色标记误通过。
func countMaterialMarkerPixels(img image.Image, want color.NRGBA, bounds core.Bounds, ratio float32) int {
	scale := func(value core.Points) float64 { return float64(value) * float64(ratio) }
	region := image.Rect(
		int(math.Floor(scale(bounds.Origin.X))), int(math.Floor(scale(bounds.Origin.Y))),
		int(math.Ceil(scale(bounds.Origin.X+bounds.Size.Width))), int(math.Ceil(scale(bounds.Origin.Y+bounds.Size.Height))),
	).Intersect(img.Bounds())
	count := 0
	for row := region.Min.Y; row < region.Max.Y; row++ {
		for column := region.Min.X; column < region.Max.X; column++ {
			got := color.NRGBAModel.Convert(img.At(column, row)).(color.NRGBA)
			if absPoints(core.Points(got.R), core.Points(want.R)) <= 8 &&
				absPoints(core.Points(got.G), core.Points(want.G)) <= 8 &&
				absPoints(core.Points(got.B), core.Points(want.B)) <= 8 {
				count++
			}
		}
	}
	return count
}

func TestMaterialMarkerRejectsStaleFrame(test *testing.T) {
	pixels := image.NewNRGBA(image.Rect(0, 0, 1200, 800))
	marker := color.NRGBA{G: 0xB0, B: 0x50, A: 0xFF}
	bounds := core.Bounds{Origin: core.Point{X: 955, Y: 98}, Size: core.Size{Width: 4, Height: 24}}
	draw.Draw(pixels, image.Rect(994, 123, 999, 153), image.NewUniform(marker), image.Point{}, draw.Src)
	if count := countMaterialMarkerPixels(pixels, marker, bounds, 1.25); count != 0 {
		test.Fatalf("误计入旧尺寸标记的 %d 个像素", count)
	}
	draw.Draw(pixels, image.Rect(1194, 123, 1199, 153), image.NewUniform(marker), image.Point{}, draw.Src)
	if count := countMaterialMarkerPixels(pixels, marker, bounds, 1.25); count != 150 {
		test.Fatalf("125%% 缩放后的标记像素=%d，期望 150", count)
	}
}

// assertMaterialCommands 检查窗口创建时公开的材质与装饰策略请求。
func assertMaterialCommands(t *testing.T, requests []nsgotest.WindowRequest, material desktop.WindowMaterial, transparent bool) {
	t.Helper()
	var gotMaterial, gotTransparent, gotShadow, gotPointer bool
	for _, request := range requests {
		switch request.Action {
		case nsgotest.WindowSetMaterial:
			gotMaterial = request.Material == material
		case nsgotest.WindowSetTransparent:
			gotTransparent = request.On == transparent
		case nsgotest.WindowSetShadow:
			gotShadow = request.On != transparent
		case nsgotest.WindowSetPointerEvents:
			pointer := desktop.WindowPointerAuto
			if transparent {
				pointer = desktop.WindowPointerPainted
			}
			gotPointer = request.PointerEvents == pointer
		}
	}
	if !gotMaterial || !gotTransparent || !gotShadow || !gotPointer {
		t.Fatalf("材质/透明/阴影/命中策略未初始化：%v/%v/%v/%v；%+v",
			gotMaterial, gotTransparent, gotShadow, gotPointer, requests)
	}
}

// assertMaterialChangeOnly 确认材质变化不重发装饰或窗口几何命令。
func assertMaterialChangeOnly(t *testing.T, requests []nsgotest.WindowRequest, material desktop.WindowMaterial) {
	t.Helper()
	gotMaterial := false
	for _, request := range requests {
		switch request.Action {
		case nsgotest.WindowSetMaterial:
			gotMaterial = request.Material == material
		case nsgotest.WindowSetFrame, nsgotest.WindowFitSize, nsgotest.WindowSetConstraints,
			nsgotest.WindowSetTransparent, nsgotest.WindowSetShadow, nsgotest.WindowSetPointerEvents:
			t.Fatalf("仅切换材质不应改变装饰或几何：材质=%v 请求=%+v", material, request)
		}
	}
	if !gotMaterial {
		t.Fatalf("未请求切换到材质 %v：%+v", material, requests)
	}
}
