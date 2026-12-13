package app

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

type telemetryReports chan telemetry.Report

func (reports telemetryReports) Send(ctx context.Context, report telemetry.Report) error {
	select {
	case reports <- report:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestTelemetrySettingsControlSender(test *testing.T) {
	reports := make(telemetryReports, 3)
	application := &Application{}
	application.SetTelemetrySender(reports, "11")
	var manager *telemetry.Manager
	panel := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		var options settingsview.TelemetryOptions
		manager, options = application.startTelemetry(test.Context(), scope)
		return settingsview.Content(scope, settingsview.Options{
			Section: core.NewSignal(scope, settingsview.SectionGeneral), Telemetry: options,
		})(scope)
	}, testDesktopEnvironment(), nsgotest.Storage(map[string]string{"telemetry.enabled": "0"}), nsgotest.Size(800, 556))
	event := telemetry.Event{Type: telemetry.EventInstall, PluginID: "dev.example.tool", PluginVersion: "1.0.0"}
	if !errors.Is(manager.Record(event), telemetry.ErrDisabled) {
		test.Fatal("没有应用已保存的统计开关")
	}
	panel.Press("id:app-settings-telemetry-privacy")
	if !panel.Exists("text:/当前已配置统计服务/") || manager.Enabled() || len(reports) != 0 {
		test.Fatal("查看隐私说明时发送器配置显示错误或触发了统计")
	}
	panel.Press("id:app-settings-telemetry")
	event.Type = telemetry.EventUse
	if err := manager.Record(event); err != nil {
		test.Fatal(err)
	}
	select {
	case report := <-reports:
		if report.Type != telemetry.EventUse || report.OSVersion != "11" || report.InstallID != manager.InstallID() {
			test.Fatal("启用后未收到含系统大版本与当前匿名标识的使用事件")
		}
	case <-time.After(time.Second):
		test.Fatal("启用后未收到报告")
	}
	panel.Press("id:app-settings-telemetry")
	if !errors.Is(manager.Record(event), telemetry.ErrDisabled) {
		test.Fatal("关闭后仍能记录事件")
	}
	manager.Close()
	if len(reports) != 0 {
		test.Fatal("关闭后仍有上报")
	}
}

// TestSettingsResetsTelemetryID 验证真实组合根接线，不创建远端 Sender 或使用用户 KV。
func TestSettingsResetsTelemetryID(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("托盘入口模拟仅在无头模式运行")
	}
	app := startTestApp(test, test.Context(), nil, noApplications, nsgotest.Storage(map[string]string{
		"telemetry.enabled": "0", "unrelated.setting": "keep",
	}))
	var oldID string
	app.Post(func() { oldID, _ = app.Storage().GetItem(telemetry.InstallIDKey) })
	app.Settle()
	if oldID == "" {
		test.Fatal("组合根未创建匿名标识")
	}
	app.ClickTrayTitle("NSpark", core.MouseButtonRight)
	app.ChoosePopup(settingsview.Title)
	panel := launcherPanel(test, app)
	panel.Press("id:app-settings-nav-general")
	panel.Press("id:app-settings-telemetry-reset")
	if panel.Find("id:app-settings-telemetry-reset-status").Text != "匿名标识已重置；统计开关保持不变" {
		test.Fatal("设置页未显示重置成功")
	}
	app.Post(func() {
		current, _ := app.Storage().GetItem(telemetry.InstallIDKey)
		if current == "" || current == oldID {
			test.Error("宿主未保存新的匿名标识")
		}
		if value, _ := app.Storage().GetItem("telemetry.enabled"); value != "0" {
			test.Error("重置标识改变了已保存的统计开关")
		}
		if value, _ := app.Storage().GetItem("unrelated.setting"); value != "keep" {
			test.Error("重置标识修改了其他配置")
		}
	})
	app.Settle()
	if panel.Find("id:app-settings-telemetry").Props.Checked {
		test.Fatal("重置标识重新开启了统计")
	}
}
