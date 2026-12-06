// Command nspark 是 Windows 桌面宿主的组合根。
package main

import (
	"context"
	"errors"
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

	// 本轮只安装登记无能力包；Host 标记不代表插件运行或授权接口已实现。
	a := app.New(windows.SettingsEntries(), windows.Applications, windows.ApplicationIcons, windows.Open, slog.Default(),
		installflow.Options{
			Policy:    installflow.DefaultPolicy(),
			OpenStore: installflow.OpenLocalStore,
		},
	)
	if err := a.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("NSpark 停止运行", "error", err)
	}
}
