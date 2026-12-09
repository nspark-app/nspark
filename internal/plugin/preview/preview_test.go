package preview

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestPreviewControlsDispatchThemeAndMaterial 验证预览壳挂载主题/材质下拉，
// 键盘选择会触发对应回调。
func TestPreviewControlsDispatchThemeAndMaterial(t *testing.T) {
	changes := make(chan string, 4)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		status := core.NewSignal(cx, "已加载")
		healthy := core.NewSignal(cx, true)
		identity := core.NewSignal(cx, "示例插件 · dev.example.preview · v0.1.0")
		theme := core.NewSignal(cx, "system")
		material := core.NewSignal(cx, "mica")

		return previewRoot(
			cx, identity, theme, material,
			func(value string) {
				theme.Set(value)
				changes <- "theme:" + value
			},
			func(value string) {
				material.Set(value)
				changes <- "material:" + value
			},
			func(*core.Scope) core.Node {
				return core.Text{TestID: "preview-plugin", Content: "plugin"}
			},
			status, healthy,
		)
	})

	app.Find("id:preview-theme")
	app.Find("id:preview-material")
	app.Find("id:preview-plugin")

	app.Press("id:preview-theme")
	app.Key("down")
	app.Key("enter")
	if got := waitPreviewChange(t, changes); got == "" {
		t.Fatal("theme select did not report a change")
	}

	app.Press("id:preview-material")
	app.Key("down")
	app.Key("enter")
	if got := waitPreviewChange(t, changes); got == "" {
		t.Fatal("material select did not report a change")
	}
}

// waitPreviewChange 等待下拉回调，避免测试在不同平台上无限阻塞。
func waitPreviewChange(t *testing.T, changes <-chan string) string {
	t.Helper()

	select {
	case changed := <-changes:
		return changed
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for preview control change")

		return ""
	}
}
