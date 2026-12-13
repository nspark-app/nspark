// Command nspark 是 Windows 桌面宿主的组合根。
package main

import (
	"context"
	"errors"
	"log"
	"log/slog"
	"os"
	"os/signal"

	"github.com/nspark-dev/nspark/internal/app"
	"github.com/nspark-dev/nspark/internal/githubaccount"
	"github.com/nspark-dev/nspark/internal/platform/windows"
	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// 沙箱插件的 console 日志由 NSGo 直接写入标准日志；入口层截断并限速。
	log.SetOutput(newJSLogWriter(os.Stderr))

	// 支持集只声明已接线的能力；安装预览仍展示声明并要求确认，Host 标记
	// 不代表公开 Host API 或用户授权已经实现。
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	a := app.New(windows.SettingsEntries(), windows.Applications, windows.ApplicationIcons, windows.Open, slog.Default(),
		installflow.Options{
			Policy:    policy,
			OpenStore: installflow.OpenLocalStore,
		},
	)
	a.EnablePreferencePersistence()
	a.EnableSyncTargetSettings()
	a.SetTelemetrySender(telemetryConfiguration())
	if clientID := os.Getenv("NSPARK_GITHUB_OAUTH_CLIENT_ID"); clientID != "" {
		client, err := githubaccount.New(githubaccount.Config{ClientID: clientID})
		if err != nil {
			slog.Error("GitHub 登录配置不可用；WebDAV 同步仍可使用")
		} else {
			a.EnableGitHubAccount(client)
		}
	}
	// 正式入口按用户设置自动检查插件更新；用户可在设置中关闭。
	a.EnableAutomaticUpdateCheck()
	if err := a.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("NSpark 停止运行", "error", err)
	}
}

func telemetryConfiguration() (telemetry.Sender, string) {
	endpoint := os.Getenv("NSPARK_TELEMETRY_ENDPOINT")
	if endpoint == "" {
		return nil, ""
	}
	token := os.Getenv("NSPARK_TELEMETRY_INGEST_TOKEN")
	sender, err := telemetry.NewHTTPSender(endpoint, token, nil)
	if err != nil {
		slog.Error("匿名统计端点配置不可用；统计保持离线")
		return nil, ""
	}
	return sender, windows.TelemetryVersion()
}
