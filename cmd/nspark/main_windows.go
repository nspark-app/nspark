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
	"github.com/nspark-dev/nspark/internal/platform/windows"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// 沙箱插件的 console 日志由 NSGo 直接写入标准日志；入口层截断并限速。
	log.SetOutput(newJSLogWriter(os.Stderr))

	// 仍只支持无能力包内嵌运行；Host 标记不代表公开 Host API 或用户授权已经实现。
	a := app.New(windows.SettingsEntries(), windows.Applications, windows.ApplicationIcons, windows.Open, slog.Default(),
		installflow.Options{
			Policy:    installflow.DefaultPolicy(),
			OpenStore: installflow.OpenLocalStore,
		},
	)
	// 正式入口按用户设置自动检查插件更新；用户可在设置中关闭。
	a.EnableAutomaticUpdateCheck()
	if err := a.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("NSpark 停止运行", "error", err)
	}
}
