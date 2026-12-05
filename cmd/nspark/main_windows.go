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
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	a := app.New(windows.SettingsEntries(), windows.Applications, windows.ApplicationIcons, windows.Open, slog.Default())
	if err := a.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("NSpark 停止运行", "error", err)
	}
}
