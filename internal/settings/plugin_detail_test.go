package settings

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const detailTestID = "dev.fixture.detail"

// detailTestRecord 只生成静态展示记录，不打开安装目录或执行入口。
func detailTestRecord(t *testing.T, enabled bool) catalog.Record {
	t.Helper()
	record := catalog.Record{
		FormatVersion: catalog.RecordFormatVersion,
		TransactionID: strings.Repeat("A", 26), Enabled: enabled,
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "detail.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
			ID: detailTestID, Name: "详情测试", Description: "不运行的静态插件详情", Version: "1.0.0",
			Entry: "bundle.js", HostAPIVersion: 1, Runtime: manifest.Runtime{NSGo: "0.5.0"},
			Capabilities: []string{"clipboard.read"}, Keywords: []string{"detail"},
		},
	}
	var err error
	record.Directory, err = catalog.VersionDirectory(detailTestID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		t.Fatal(err)
	}

	return record
}

type detailTestRequest struct {
	expected catalog.Record
	enabled  bool
}

// detailTestUninstall 记录一次卸载请求及其“同时删除数据”选择。
type detailTestUninstall struct {
	record     catalog.Record
	deleteData bool
}

// detailTestHarness 将请求与结果分开，证明 UI 不自行乐观更新状态。
type detailTestHarness struct {
	app        *nsgotest.App
	surface    *nsgotest.Surface
	state      *core.Signal[*installflow.State]
	scope      *core.Scope
	requests   chan detailTestRequest
	uninstalls chan detailTestUninstall
	clears     chan catalog.Record
	opens      chan catalog.Record
}

func startDetailTest(t *testing.T, record catalog.Record) *detailTestHarness {
	t.Helper()
	h := &detailTestHarness{
		requests:   make(chan detailTestRequest, 4),
		uninstalls: make(chan detailTestUninstall, 4),
		clears:     make(chan catalog.Record, 4),
		opens:      make(chan catalog.Record, 4),
	}
	h.app = nsgotest.StartApp(t, func(cx *core.Scope) {
		h.scope = cx
		h.state = core.NewSignal(cx, &installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record.Clone()}})
		section := core.NewSignal(cx, SectionPlugins)
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: section,
			Plugins: InstallViewOptions{
				State: func() installflow.State { return h.state.Get().Clone() },
				SetEnabled: func(expected catalog.Record, enabled bool) {
					h.requests <- detailTestRequest{expected: expected, enabled: enabled}
				},
				Open: func(expected catalog.Record) {
					h.opens <- expected.Clone()
				},
				Uninstall: func(expected catalog.Record, deleteData bool) {
					h.uninstalls <- detailTestUninstall{record: expected.Clone(), deleteData: deleteData}
				},
				ClearData: func(expected catalog.Record) {
					h.clears <- expected.Clone()
				},
			},
		}))
	}, testDesktopEnvironment())
	h.surface = settingsTestSurface(t, h.app)
	h.surface.Press("id:plugin-record-" + record.Manifest.ID)
	h.surface.WaitFor("id:plugin-detail", time.Second)

	return h
}

func (h *detailTestHarness) publish(state installflow.State) {
	snapshot := state.Clone()
	h.app.Post(func() { h.state.Set(&snapshot) })
	h.app.Settle()
}

// 每个顶层用例只启动一次 App，官方原生 CLI 可分别隔离 Windows 绘制设备。
func TestPluginDetailEnableWithoutOptimisticUpdate(t *testing.T) {
	testPluginDetailRequestsExactState(t, false)
}

func TestPluginDetailDisableWithoutOptimisticUpdate(t *testing.T) {
	testPluginDetailRequestsExactState(t, true)
}

func testPluginDetailRequestsExactState(t *testing.T, enabled bool) {
	t.Helper()
	record := detailTestRecord(t, enabled)
	h := startDetailTest(t, record)
	if h.surface.Exists("id:plugin-list") || h.surface.Find("id:plugin-detail-name").Text != record.Manifest.Name {
		t.Fatal("detail did not replace only the right-hand plugin content")
	}
	if !h.surface.Exists("id:app-settings-sidebar") ||
		h.surface.Find("id:plugin-detail-status").Text != pluginEnabledLabel(enabled) {
		t.Fatal("detail lost sidebar or exact enabled status")
	}
	h.surface.Press("id:plugin-detail-settings")
	h.surface.WaitFor("id:plugin-detail-settings-popup", time.Second)
	if h.surface.Find("id:plugin-detail-enabled").Props.Checked != enabled {
		t.Fatal("switch did not reflect the installed record")
	}
	h.surface.Press("id:plugin-detail-enabled")
	select {
	case request := <-h.requests:
		if request.enabled == enabled || !reflect.DeepEqual(request.expected, record) {
			t.Fatalf("request = %+v; want complete record and explicit opposite target", request)
		}
		request.expected.Manifest.Capabilities[0] = "changed-by-caller"
	default:
		t.Fatal("switch did not submit the user action")
	}
	if h.surface.Find("id:plugin-detail-status").Text != pluginEnabledLabel(enabled) {
		t.Fatal("unconfirmed request optimistically changed the status")
	}
	h.surface.Press("id:plugin-detail-settings")
	if h.surface.Find("id:plugin-detail-enabled").Props.Checked != enabled {
		t.Fatal("unconfirmed request optimistically changed the switch")
	}
	h.surface.Key("Escape")

	// 唯一的状态来源是后台发布；确认后不跳到安装完成页。
	target := record.Clone()
	target.Enabled = !enabled
	h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{target}})
	if h.surface.Find("id:plugin-detail-status").Text != pluginEnabledLabel(target.Enabled) ||
		h.surface.Find("id:plugin-detail-capabilities").Text != "clipboard.read" ||
		!strings.Contains(strings.Join(h.surface.Texts(), "\n"), "声明能力") ||
		!strings.Contains(strings.Join(h.surface.Texts(), "\n"), "下次启动实例时生效") {
		t.Fatal("confirmed result did not update detail, or request aliased the source record")
	}
	h.surface.Press("id:plugin-detail-back")
	h.surface.Find("id:plugin-list")
	if h.surface.Find("id:plugin-record-status-"+detailTestID).Text != pluginEnabledLabel(target.Enabled) {
		t.Fatal("list status differs from detail result")
	}
}

func TestPluginDetailKeepsContentWhileChangingOrRecovery(t *testing.T) {
	record := detailTestRecord(t, true)
	h := startDetailTest(t, record)
	for _, tc := range []struct {
		name  string
		state installflow.State
	}{
		{name: "changing", state: installflow.State{Phase: installflow.ChangingEnabled, Message: "正在更改插件状态…"}},
		{name: "recovery", state: installflow.State{Phase: installflow.Idle, Error: true, RecoveryRequired: true, Message: "状态已更改，但需要恢复"}},
	} {
		// 同一 App 的发布与输入留在建图的父 goroutine，子用例只断言脱图快照。
		tc.state.Records = []catalog.Record{record.Clone()}
		h.publish(tc.state)
		h.surface.Find("id:plugin-detail")
		progress := h.surface.Exists("id:plugin-progress")
		h.surface.Press("id:plugin-detail-settings")
		control := h.surface.Find("id:plugin-detail-enabled")
		uninstall, open := h.surface.Find("id:plugin-detail-uninstall"), h.surface.Find("id:plugin-detail-open")
		h.surface.Key("Escape")
		detailRemains := h.surface.Exists("id:plugin-detail")
		t.Run(tc.name, func(t *testing.T) {
			if progress {
				t.Fatal("state change replaced detail with installation progress")
			}
			if !control.Props.Disabled || !control.Props.Checked {
				t.Fatal("busy or recovery switch did not preserve confirmed value and reject further input")
			}
			if !uninstall.Props.Disabled {
				t.Fatal("busy or recovery detail allowed uninstall")
			}
			if !open.Props.Disabled {
				t.Fatal("busy or recovery detail allowed open")
			}
			if !detailRemains {
				t.Fatal("Escape on the settings dropdown left the detail")
			}
		})
	}
	select {
	case request := <-h.requests:
		t.Fatalf("busy/recovery view submitted an action: %+v", request)
	default:
	}
	select {
	case request := <-h.uninstalls:
		t.Fatalf("busy/recovery view submitted an uninstall: %+v", request)
	default:
	}
	select {
	case request := <-h.opens:
		t.Fatalf("busy/recovery view submitted an open: %+v", request)
	default:
	}
}

// TestPluginDetailOpenRequiresEnabledAndStable 验证打开动作只提交当前已启用记录，
// 禁用或忙碌时按钮拒绝输入，提交的是与来源隔离的完整副本。
func TestPluginDetailOpenRequiresEnabledAndStable(t *testing.T) {
	record := detailTestRecord(t, true)
	h := startDetailTest(t, record)

	// 禁用记录：按钮不可用，也不会提交打开请求。
	disabled := record.Clone()
	disabled.Enabled = false
	h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{disabled}})
	if open := h.surface.Find("id:plugin-detail-open"); !open.Props.Disabled {
		t.Fatal("disabled plugin allowed open")
	}
	select {
	case got := <-h.opens:
		t.Fatalf("disabled plugin submitted open: %+v", got)
	default:
	}

	// 启用记录：按钮恢复可用并提交完整副本；详情不因提交而离开。
	h.publish(installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}})
	if open := h.surface.Find("id:plugin-detail-open"); open.Props.Disabled {
		t.Fatal("enabled plugin rejected open")
	}
	h.surface.Press("id:plugin-detail-open")
	select {
	case got := <-h.opens:
		if !reflect.DeepEqual(got, record) {
			t.Fatalf("open request = %+v, want %+v", got, record)
		}
		got.Manifest.Capabilities[0] = "changed-by-caller"
	default:
		t.Fatal("open did not submit the user action")
	}
	h.surface.Find("id:plugin-detail")
}

// TestPluginDetailUninstallRequiresConfirmation 验证卸载只在危险确认按钮后提交，
// 取消或 Esc 只关闭弹层，后台发布空记录后详情回到插件列表。
func TestPluginDetailUninstallRequiresConfirmation(t *testing.T) {
	record := detailTestRecord(t, true)
	h := startDetailTest(t, record)

	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	select {
	case request := <-h.uninstalls:
		t.Fatalf("opening the dialog submitted uninstall: %+v", request)
	default:
	}

	// Esc 只关闭弹层，不离开详情，也不提交卸载。
	h.surface.Key("Escape")
	h.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)
	h.surface.Find("id:plugin-detail")

	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	h.surface.Press("id:plugin-uninstall-cancel")
	h.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)
	select {
	case request := <-h.uninstalls:
		t.Fatalf("cancel submitted uninstall: %+v", request)
	default:
	}

	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	h.surface.Press("id:plugin-uninstall-confirm")
	h.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)
	select {
	case request := <-h.uninstalls:
		if !reflect.DeepEqual(request.record, record) || request.deleteData {
			t.Fatalf("uninstall request = %+v, want record without data deletion", request)
		}
		request.record.Manifest.Capabilities[0] = "changed-by-caller"
	default:
		t.Fatal("confirm did not submit uninstall")
	}

	// 只有后台确认的移除才清空详情；状态文本来自发布快照。
	h.publish(installflow.State{
		Phase: installflow.Idle, Message: installflow.MessageUninstalled,
	})
	if h.surface.Exists("id:plugin-detail") {
		t.Fatal("confirmed uninstall kept the removed detail")
	}
	h.surface.Find("id:plugin-list")
	h.surface.Find("id:plugin-status >> text:" + installflow.MessageUninstalled)
}

// TestPluginDetailUninstallCanDeleteData 验证“同时删除插件数据”默认不勾选，
// 勾选后卸载请求携带该选择；关闭确认框后下一次打开恢复默认保留。
func TestPluginDetailUninstallCanDeleteData(t *testing.T) {
	record := detailTestRecord(t, true)
	h := startDetailTest(t, record)

	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	if h.surface.Find("id:plugin-uninstall-delete-data").Props.Checked {
		t.Fatal("delete-data option must default to unchecked")
	}
	h.surface.Press("id:plugin-uninstall-delete-data")
	if !h.surface.Find("id:plugin-uninstall-delete-data").Props.Checked {
		t.Fatal("delete-data option did not toggle")
	}
	h.surface.Press("id:plugin-uninstall-confirm")
	h.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)
	select {
	case request := <-h.uninstalls:
		if !request.deleteData || !reflect.DeepEqual(request.record, record) {
			t.Fatalf("uninstall request = %+v, want record with data deletion", request)
		}
	case <-time.After(time.Second):
		t.Fatal("confirm did not submit uninstall")
	}

	// 再次打开确认框必须回到未勾选，不能沿用上一次的删除选择。
	h.surface.Press("id:plugin-detail-uninstall")
	h.surface.WaitFor("id:plugin-uninstall-dialog", time.Second)
	if h.surface.Find("id:plugin-uninstall-delete-data").Props.Checked {
		t.Fatal("delete-data option leaked into the next uninstall")
	}
	h.surface.Press("id:plugin-uninstall-cancel")
}

// TestPluginDetailUninstallCancellationKeepsDataDefault 验证取消过的删除选择不会进入后续卸载请求。
func TestPluginDetailUninstallCancellationKeepsDataDefault(test *testing.T) {
	record := detailTestRecord(test, true)
	harness := startDetailTest(test, record)
	for _, action := range []string{"button", "escape", "backdrop", "enter"} {
		harness.surface.Press("id:plugin-detail-uninstall")
		harness.surface.Press("id:plugin-uninstall-delete-data")
		switch action {
		case "button":
			harness.surface.Press("id:plugin-uninstall-cancel")
		case "escape":
			harness.surface.Key("Escape")
		case "backdrop":
			harness.surface.PressAt("id:plugin-uninstall-backdrop", core.Point{X: 10, Y: 10})
		case "enter":
			harness.surface.Focus("id:plugin-uninstall-cancel")
			harness.surface.Key("Enter")
		}
		harness.surface.WaitForGone("id:plugin-uninstall-dialog", time.Second)
		if len(harness.uninstalls) != 0 {
			test.Fatalf("%s 取消时提交了卸载", action)
		}
		harness.surface.Press("id:plugin-detail-uninstall")
		if harness.surface.Find("id:plugin-uninstall-delete-data").Props.Checked {
			test.Fatalf("%s 取消后仍继承了删除数据选择", action)
		}
		harness.surface.Press("id:plugin-uninstall-confirm")
		select {
		case request := <-harness.uninstalls:
			if request.deleteData || !reflect.DeepEqual(request.record, record) {
				test.Fatalf("%s 取消后的下一次卸载不再默认保留数据", action)
			}
		default:
			test.Fatalf("%s 取消后未能再次确认卸载", action)
		}
	}
}

func TestPluginDetailDeleteDataIndicatorMatchesChoice(test *testing.T) {
	harness := startDetailTest(test, detailTestRecord(test, true))
	harness.app.Post(func() { harness.scope.SetAppearance(core.AppearanceLight) })
	harness.app.Settle()
	harness.surface.Press("id:plugin-detail-uninstall")
	if harness.surface.Exists("id:plugin-uninstall-delete-data-mark") {
		test.Fatal("默认保留数据却显示了勾选标记")
	}
	if nsgotest.Target() == "windows" {
		harness.surface.Screenshot("plugin-uninstall-preserve-data")
	}
	harness.surface.Focus("id:plugin-uninstall-delete-data")
	harness.surface.Key("Space")
	if harness.surface.Find("id:plugin-uninstall-delete-data-mark").Text != "✓" {
		test.Fatal("明确勾选删除数据后未显示标记")
	}
	harness.app.Post(func() { harness.scope.SetAppearance(core.AppearanceDark) })
	harness.app.Settle()
	if !harness.surface.Find("id:plugin-uninstall-delete-data").Props.Checked ||
		harness.surface.Find("id:plugin-uninstall-delete-data-mark").Text != "✓" {
		test.Fatal("主题重绘丢失当前确认框的删除选择")
	}
	if nsgotest.Target() == "windows" {
		harness.surface.Screenshot("plugin-uninstall-delete-data-selected")
	}
	harness.surface.Press("id:plugin-uninstall-cancel")
	harness.surface.Press("id:plugin-detail-uninstall")
	if harness.surface.Exists("id:plugin-uninstall-delete-data-mark") ||
		harness.surface.Find("id:plugin-uninstall-delete-data").Props.Checked || len(harness.uninstalls) != 0 {
		test.Fatal("取消后保留了删除标记或触发卸载")
	}
	harness.surface.Press("id:plugin-uninstall-cancel")
}

// TestPluginDetailClearDataRequiresConfirmation 验证清除数据只在确认后提交，
// 取消或 Esc 只关闭弹层，且不会触发卸载或改变插件状态。
func TestPluginDetailClearDataRequiresConfirmation(t *testing.T) {
	record := detailTestRecord(t, true)
	h := startDetailTest(t, record)

	h.surface.Press("id:plugin-detail-clear-data")
	h.surface.WaitFor("id:plugin-clear-data-dialog", time.Second)
	select {
	case request := <-h.clears:
		t.Fatalf("opening the dialog submitted clear: %+v", request)
	default:
	}
	h.surface.Press("id:plugin-clear-data-cancel")
	h.surface.WaitForGone("id:plugin-clear-data-dialog", time.Second)
	h.surface.Find("id:plugin-detail")

	h.surface.Press("id:plugin-detail-clear-data")
	h.surface.WaitFor("id:plugin-clear-data-dialog", time.Second)
	h.surface.Press("id:plugin-clear-data-confirm")
	h.surface.WaitForGone("id:plugin-clear-data-dialog", time.Second)
	select {
	case request := <-h.clears:
		if !reflect.DeepEqual(request, record) {
			t.Fatalf("clear request = %+v, want %+v", request, record)
		}
	case <-time.After(time.Second):
		t.Fatal("confirm did not submit clear data")
	}
	select {
	case request := <-h.uninstalls:
		t.Fatalf("clear data submitted uninstall: %+v", request)
	default:
	}
	if !h.surface.Exists("id:plugin-detail") {
		t.Fatal("clearing data closed the detail unexpectedly")
	}
}

// TestPluginDetailMaterialKeepsPopoverAndConfirmation 验证详情不再用实色整页遮住材质，
// 设置浮层、开关与卸载确认在材质/高对比度变化时保留原节点及明确危险状态。
func TestPluginDetailMaterialKeepsPopoverAndConfirmation(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("材质报告模型仅在无头测试中设置，原生视觉需单独实机验证")
	}
	const title = "详情叠色测试"
	record := detailTestRecord(t, false)
	canceled, uninstalled := 0, 0
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		desktop.OpenWindow(scope, desktop.WindowOptions{Title: title, Width: Width, Height: Height}, Content(scope, Options{
			Section: core.NewSignal(scope, SectionPlugins),
			Plugins: InstallViewOptions{
				State: func() installflow.State {
					return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}
				},
				SetEnabled: func(catalog.Record, bool) {},
				Uninstall:  func(catalog.Record, bool) { uninstalled++ },
				Cancel:     func() { canceled++ },
			},
		}))
	}, testDesktopEnvironment())
	surface := app.Surface("title:" + title)
	rowID := surface.Find("id:plugin-record-" + record.Manifest.ID).ID
	app.SetWindowEnvironment(title, func(env *core.Environment) { env.WindowMaterial = desktop.WindowMaterialMica })
	card, control := settingsMaterialTestColors(false)
	colors := settingsColorsFor(false)
	row := surface.Find("id:plugin-record-" + record.Manifest.ID)
	if row.ID != rowID || row.Style.Background != card || row.Style.Opacity != 1 {
		t.Fatal("实际材质没有原位更新插件卡片叠色")
	}
	surface.Press("id:plugin-record-" + record.Manifest.ID)
	if _, _, _, alpha := surface.Find("id:plugin-detail").Style.Background.Components(); alpha != 0 {
		t.Fatal("插件详情仍用不透明整页底色遮住材质")
	}
	// 卸载入口的危险文字保持实色，交互反馈只在底层叠色。
	surface.Hover("id:plugin-detail-uninstall")
	if _, _, _, alpha := surface.Find("id:plugin-detail-uninstall").Style.Background.Components(); alpha <= 0 || alpha >= 1 {
		t.Fatal("普通危险入口悬停仍用不透明固定底色")
	}
	if got := surface.Find("id:plugin-detail-uninstall >> text:卸载").TextStyle.Color; got != colors.danger {
		t.Fatal("普通危险入口悬停淡化了危险文字")
	}
	surface.HoverOut()
	surface.Press("id:plugin-detail-settings")
	rootID := surface.Find("id:app-settings").ID
	detailID := surface.Find("id:plugin-detail").ID
	triggerID := surface.Find("id:plugin-detail-settings").ID
	popupID := surface.Find("id:plugin-detail-settings-popup").ID
	switchID := surface.Find("id:plugin-detail-enabled").ID
	for _, tc := range []struct {
		name     string
		material desktop.WindowMaterial
		contrast bool
	}{
		{name: "云母保留浮层", material: desktop.WindowMaterialMica},
		{name: "高对比实色", material: desktop.WindowMaterialMica, contrast: true},
		{name: "无材质实色"},
		{name: "亚克力叠色", material: desktop.WindowMaterialAcrylic},
	} {
		// 浮层保持同一生命周期；材质更新及查询留在建图的父 goroutine。
		app.SetWindowEnvironment(title, func(env *core.Environment) {
			env.WindowMaterial, env.IncreaseContrast = tc.material, tc.contrast
		})
		popup := *surface.Find("id:plugin-detail-settings-popup")
		layer := *surface.Find("role:dialog") // base.Popover 为真实叠色容器声明 dialog 角色。
		trigger := *surface.Find("id:plugin-detail-settings")
		switchView := *surface.Find("id:plugin-detail-enabled")
		detail, root := *surface.Find("id:plugin-detail"), *surface.Find("id:app-settings")
		t.Run(tc.name, func(t *testing.T) {
			wantControl, wantPopup := colors.control, colors.card
			if tc.material != desktop.WindowMaterialNone && !tc.contrast {
				wantControl, wantPopup = control, colors.background.Faded(0.96)
			}
			if popup.ID != popupID || layer.Style.Background != wantPopup ||
				trigger.ID != triggerID || trigger.Style.Background != wantControl || trigger.Style.Opacity != 1 ||
				switchView.ID != switchID || switchView.Props.Checked || switchView.Style.Opacity != 1 ||
				detail.ID != detailID || root.ID != rootID {
				t.Fatal("材质切换重挂详情浮层/开关、改变状态或没有更新叠色")
			}
			if canceled != 0 || uninstalled != 0 {
				t.Fatal("材质/高对比度样式更新提交了安装会话动作")
			}
		})
	}
	surface.Key("escape")
	surface.Press("id:plugin-detail-uninstall")
	confirmID := surface.Find("id:plugin-uninstall-dialog").ID
	app.SetWindowEnvironment(title, func(env *core.Environment) { env.IncreaseContrast = true })
	confirm := surface.Find("id:plugin-uninstall-dialog")
	if confirm.ID != confirmID || confirm.Style.Background != colors.card || confirm.Style.Opacity != 1 ||
		surface.Find("id:plugin-uninstall-confirm").Style.Background != colors.danger {
		t.Fatal("高对比度回退没有保留实色卸载确认和危险按钮")
	}
	surface.Focus("id:plugin-uninstall-confirm")
	button := surface.Find("id:plugin-uninstall-confirm")
	if button.Style.Outline.Width != 2 || button.Style.Outline.Color != colors.danger || button.Style.Opacity != 1 {
		t.Fatal("危险确认焦点不可读或淡化了文字")
	}
	surface.Key("escape")
	if canceled != 0 || uninstalled != 0 || surface.Find("id:plugin-detail").ID != detailID {
		t.Fatal("取消卸载确认改变了详情或安装会话")
	}
}

func TestPluginDetailEscapeAndThemePreserveSelection(t *testing.T) {
	record := detailTestRecord(t, false)
	h := startDetailTest(t, record)
	h.surface.Press("id:plugin-detail-settings")
	h.surface.Key("Escape")
	h.surface.WaitForGone("id:plugin-detail-settings-popup", time.Second)
	h.surface.Find("id:plugin-detail")

	h.app.Post(func() { h.scope.SetAppearance(core.AppearanceDark) })
	h.app.Settle()
	h.surface.Find("id:plugin-detail")
	h.surface.Press("id:plugin-detail-settings")
	h.surface.Find("id:plugin-detail-enabled")
	h.surface.Key("Escape")
	h.surface.Key("Escape")
	h.surface.WaitFor("id:plugin-list", time.Second)
	if h.surface.Exists("id:plugin-detail") {
		t.Fatal("second Escape did not return from detail to the plugin list")
	}
	select {
	case <-h.requests:
		t.Fatal("navigation or theme change submitted an enabled-state write")
	default:
	}
}

// TestPluginDetailCapabilityGrantToggle 验证能力开关提交撤销请求并显示已撤销。
func TestPluginDetailCapabilityGrantToggle(t *testing.T) {
	record := detailTestRecord(t, true)
	record.Manifest.Capabilities = append(record.Manifest.Capabilities, "process.launch", "process.query")
	grants := []string{"clipboard.read"}
	var oldInstance *core.Signal[bool]
	requests := make(chan struct {
		capability string
		granted    bool
	}, 1)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		oldInstance = core.NewSignal(cx, true)
		openSettingsTestContent(t, cx, Content(cx, Options{
			Section: core.NewSignal(cx, SectionPlugins),
			Plugins: InstallViewOptions{
				State: func() installflow.State {
					return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}
				},
				CapabilityGrants: func(catalog.Record) PluginPermissions {
					permissions := PluginPermissions{Granted: slices.Clone(grants), Pending: []string{"process.launch"}}
					if oldInstance.Get() && !slices.Contains(grants, "clipboard.read") {
						permissions.RestartRequired = []string{"clipboard.read"}
					}
					return permissions
				},
				SetCapabilityGrant: func(_ catalog.Record, capability string, granted bool) {
					requests <- struct {
						capability string
						granted    bool
					}{capability: capability, granted: granted}
					if granted {
						grants = append(grants, capability)
					} else {
						grants = slices.DeleteFunc(grants, func(value string) bool { return value == capability })
					}
				},
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	surface.Press("id:plugin-record-" + record.Manifest.ID)
	surface.WaitFor("id:plugin-detail-grants", time.Second)
	if notice := surface.Find("id:plugin-detail-capability-notice").Text; strings.Count(notice, "以当前用户权限运行") != 1 ||
		!strings.Contains(notice, "无法收回") || !surface.Exists("text:/重启插件后生效/") {
		t.Fatalf("辅助程序权限或重启提示缺失：%q", notice)
	}
	if !surface.Find("id:plugin-capability-clipboard.read").Props.Checked {
		t.Fatal("安装确认后能力应默认授予")
	}
	if surface.Find("id:plugin-capability-status-process.launch").Text != "首次使用时确认" ||
		surface.Find("id:plugin-capability-status-process.query").Text != "已撤销" {
		t.Fatal("未区分待确认和已撤销的能力")
	}

	surface.Press("id:plugin-capability-clipboard.read")
	select {
	case request := <-requests:
		if request.capability != "clipboard.read" || request.granted {
			t.Fatalf("撤销请求 = %+v", request)
		}
	case <-time.After(time.Second):
		t.Fatal("能力开关没有提交撤销请求")
	}
	if got := surface.Find("id:plugin-capability-status-clipboard.read").Text; got != "已撤销 · 重启插件后生效" {
		t.Fatalf("旧实例仍运行时的撤销提示 = %q", got)
	}
	app.Post(func() { oldInstance.Set(false) })
	app.Settle()
	if got := surface.Find("id:plugin-capability-status-clipboard.read").Text; got != "已撤销" {
		t.Fatalf("旧实例退出后的撤销提示 = %q", got)
	}
	if surface.Find("id:plugin-capability-clipboard.read").Props.Checked {
		t.Fatal("撤销后开关仍选中")
	}
}
