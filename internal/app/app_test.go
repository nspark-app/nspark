package app

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/search"
)

// TestMain 为 Windows 原生面板用例注册 NSGo 测试入口。
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestLauncherTrayAndQuit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("托盘点击模拟只在无头模式可用")
	}
	a := startTestApp(t, t.Context(), nil, noApplications, nsgotest.HotKeyTaken("alt+space"))
	panel := launcherPanel(t, a)
	if !panel.Config().HideOnBlur || !panel.Exists("id:launcher-query") {
		t.Fatal("启动器应在原生失焦隐藏面板内显示搜索框")
	}
	if panel.Close() {
		t.Fatal("关闭请求不应销毁启动器面板")
	}

	a.ClickTrayTitle("NSpark", core.MouseButtonRight)
	if !slices.ContainsFunc(a.PopupMenu, func(item nsgotest.MenuItem) bool {
		return item.Label == "Alt+Space 已被占用" && item.Disabled
	}) {
		t.Fatal("托盘未报告全局快捷键冲突")
	}
	a.ChoosePopup("打开 NSpark")
	if a.Quits != 0 {
		t.Fatal("唤起启动器不应退出宿主")
	}

	a.ClickTrayTitle("NSpark", core.MouseButtonRight)
	a.ChoosePopup("退出 NSpark")
	if a.Quits != 1 {
		t.Fatalf("退出请求次数 = %d，期望 1", a.Quits)
	}
}

func TestNativeLauncherCloseHidesPanel(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 NSGo Windows 原生窗口状态")
	}
	a := startTestApp(t, t.Context(), nil, noApplications)
	panel := launcherPanel(t, a)
	panel.WaitUntil(time.Second, func() bool { return panel.WindowState().Visible })
	if panel.Close() {
		t.Fatal("关闭请求不应销毁启动器面板")
	}
	panel.WaitUntil(time.Second, func() bool { return !panel.WindowState().Visible })
	if launcherPanel(t, a) != panel {
		t.Fatal("隐藏后应保留原面板供下次唤起")
	}
}

func TestSettingsRemainSearchableWhenAppScanReturnsPartialResults(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例在无头模式控制开始菜单扫描的完成时机")
	}
	settings := []search.Entry{{ID: "sound", Title: "声音设置", Kind: search.Setting}}
	release := make(chan struct{})
	a := startTestApp(t, t.Context(), settings, func(ctx context.Context) ([]search.Entry, error) {
		select {
		case <-release:
			return []search.Entry{{ID: "editor", Title: "文字编辑器"}}, context.DeadlineExceeded
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	panel := launcherPanel(t, a)

	// 应用索引仍在加载时，设置结果应独立可用。
	panel.Type("id:launcher-query", "声音")
	panel.Find("role:option 声音设置")
	panel.Key("Escape")
	panel.Type("id:launcher-query", "编辑器")
	panel.Find("text:未找到匹配结果")

	close(release)
	panel.WaitFor("role:option 文字编辑器", time.Second)
	panel.Key("Escape")
	panel.Type("id:launcher-query", "声音")
	panel.Find("role:option 声音设置")
}

func TestApplicationCancellationRequestsQuit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例观察无头应用的退出请求")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan struct{})
	stopped := make(chan error, 1)
	a := startTestApp(t, ctx, nil, func(loadCtx context.Context) ([]search.Entry, error) {
		close(started)
		<-loadCtx.Done()
		stopped <- loadCtx.Err()
		return nil, loadCtx.Err()
	})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("开始菜单扫描未启动")
	}
	cancel()
	a.WaitUntil(time.Second, func() bool { return a.Quits == 1 })
	select {
	case err := <-stopped:
		if err != context.Canceled {
			t.Fatalf("扫描退出原因 = %v，期望 context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("应用退出未取消开始菜单扫描")
	}
}

func startTestApp(t *testing.T, ctx context.Context, settings []search.Entry,
	load func(context.Context) ([]search.Entry, error), opts ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	host := New(settings, load, func(search.Entry) error { return nil },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return nsgotest.StartApp(t, func(cx *core.Scope) { host.start(ctx, cx) },
		append(opts, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))...)
}

func noApplications(context.Context) ([]search.Entry, error) { return nil, nil }

func launcherPanel(t *testing.T, a *nsgotest.App) *nsgotest.Surface {
	t.Helper()
	var panels []*nsgotest.Surface
	for _, surface := range a.Surfaces() {
		if surface.Config().Kind == nsgotest.SurfacePanel {
			panels = append(panels, surface)
		}
	}
	if len(panels) != 1 {
		t.Fatalf("期望一个启动器面板，实际 %d 个", len(panels))
	}
	return panels[0]
}
