package app

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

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
