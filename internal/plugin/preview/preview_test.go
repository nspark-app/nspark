package preview

import (
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"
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

// TestPreviewHotHostOwnerLifecycle 记录 NSGo 0.5.0 的原地热更新边界，不调用产品搜索桥。
// 顶层旧监听继续收到事件是需要防范的限制，不是插件 API 的保证。
func TestPreviewHotHostOwnerLifecycle(t *testing.T) {
	const observe = `import { cleanup, host, Text } from "nsgo";
function observe(version, guardReply = false) {
  let active = true;
  const remove = host.on("probe.tick", () => host.post("probe.record", "tick:" + version));
  cleanup(() => { active = false; remove(); });
  host.call("probe.wait", version).then(() => {
    if (!guardReply || active) host.post("probe.record", "reply:" + version);
  });
}
`
	for _, tc := range []struct {
		name, source           string
		wantTicks, wantReplies []string
	}{
		{
			name: "component",
			source: observe + `export function Probe() {
  observe("VERSION"); return <Text>VERSION</Text>;
}`,
			wantTicks: []string{"tick:after"}, wantReplies: []string{"reply:before", "reply:after"},
		},
		{
			// 取消事件订阅不会取消已发出的 Promise；组件销毁后还要忽略迟到结果。
			name: "component_guarded",
			source: observe + `export function Probe() {
  observe("VERSION", true); return <Text>VERSION</Text>;
}`,
			wantTicks: []string{"tick:after"}, wantReplies: []string{"reply:after"},
		},
		{
			name: "module",
			source: observe + `observe("VERSION");
export function Probe() { return <Text>VERSION</Text>; }`,
			wantTicks: []string{"tick:before", "tick:after"}, wantReplies: []string{"reply:before", "reply:after"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const sibling = `import { Text } from "nsgo"; export function Sibling() { return <Text>VERSION</Text>; }`
			module := func(source, version string) *fstest.MapFile {
				return &fstest.MapFile{Data: []byte(strings.ReplaceAll(source, "VERSION", version))}
			}
			files := fstest.MapFS{
				"App.tsx": {Data: []byte(`import { mount, View } from "nsgo";
import { Probe } from "./probe"; import { Sibling } from "./sibling";
mount(() => <View><Probe /><Sibling /></View>);`)},
				"probe.tsx": module(tc.source, "before"), "sibling.tsx": module(sibling, "one"),
			}
			compile := func() string {
				t.Helper()
				b, err := bundler.CompileHot(files, "App.tsx")
				if err != nil {
					t.Fatal(err)
				}
				return b
			}

			// 从 Go 侧记录所有回调，避免旧监听只改动已移除控件而被误判为已清理。
			host := core.NewHost()
			var recorded []string
			var pending []*core.HostCall
			host.Handle("probe.record", func(c *core.HostCall) { recorded = append(recorded, c.Data.(string)) })
			host.Handle("probe.wait", func(c *core.HostCall) { pending = append(pending, c) })
			render, update := tsx.Hot("App.tsx", compile())
			app := nsgotest.Start(t, render, nsgotest.Host(host))
			reload := func() {
				t.Helper()
				next := compile()
				app.Post(func() { update(next) })
				app.Settle()
			}
			tick := func() {
				t.Helper()
				if err := host.Send("probe.tick", nil); err != nil {
					t.Fatal(err)
				}
				app.Settle()
			}
			expect := func(want ...string) {
				t.Helper()
				if !slices.Equal(recorded, want) {
					t.Fatalf("Host callbacks = %q, want %q", recorded, want)
				}
				recorded = nil
			}

			files["sibling.tsx"] = module(sibling, "two")
			reload()
			app.Find("text:two")
			tick()
			expect("tick:before")

			files["probe.tsx"] = module(tc.source, "after")
			reload()
			app.Find("text:after")
			tick()
			expect(tc.wantTicks...)

			// 两个请求均从 JS 发起；先完成编辑前的请求，再完成编辑后的请求。
			if len(pending) != 2 || pending[0].Data != "before" || pending[1].Data != "after" {
				t.Fatalf("unexpected deferred calls: %+v", pending)
			}
			for _, call := range pending {
				call.Resolve("ok")
				app.Settle()
			}
			expect(tc.wantReplies...)
		})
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
