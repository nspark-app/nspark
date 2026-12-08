package settings

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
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
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "detail.nspark"},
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

// detailTestHarness 将请求与结果分开，证明 UI 不自行乐观更新状态。
type detailTestHarness struct {
	app        *nsgotest.App
	surface    *nsgotest.Surface
	state      *core.Signal[*installflow.State]
	scope      *core.Scope
	requests   chan detailTestRequest
	uninstalls chan catalog.Record
	opens      chan catalog.Record
}

func startDetailTest(t *testing.T, record catalog.Record) *detailTestHarness {
	t.Helper()
	h := &detailTestHarness{
		requests:   make(chan detailTestRequest, 4),
		uninstalls: make(chan catalog.Record, 4),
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
				Uninstall: func(expected catalog.Record) {
					h.uninstalls <- expected.Clone()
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
		h.surface.Find("id:plugin-detail-capabilities").Text != "clipboard.read" {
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
		t.Run(tc.name, func(t *testing.T) {
			tc.state.Records = []catalog.Record{record.Clone()}
			h.publish(tc.state)
			h.surface.Find("id:plugin-detail")
			if h.surface.Exists("id:plugin-progress") {
				t.Fatal("state change replaced detail with installation progress")
			}
			h.surface.Press("id:plugin-detail-settings")
			control := h.surface.Find("id:plugin-detail-enabled")
			if !control.Props.Disabled || !control.Props.Checked {
				t.Fatal("busy or recovery switch did not preserve confirmed value and reject further input")
			}
			if uninstall := h.surface.Find("id:plugin-detail-uninstall"); !uninstall.Props.Disabled {
				t.Fatal("busy or recovery detail allowed uninstall")
			}
			if open := h.surface.Find("id:plugin-detail-open"); !open.Props.Disabled {
				t.Fatal("busy or recovery detail allowed open")
			}
			h.surface.Key("Escape")
			if !h.surface.Exists("id:plugin-detail") {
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
		if !reflect.DeepEqual(request, record) {
			t.Fatalf("uninstall request = %+v, want %+v", request, record)
		}
		request.Manifest.Capabilities[0] = "changed-by-caller"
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
