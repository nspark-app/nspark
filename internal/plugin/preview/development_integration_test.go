package preview

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
)

func TestDevelopmentEntryHostOnlyProvidesSelectedParameters(test *testing.T) {
	source := []byte(`import {host, mount, signal, Text} from "nsgo";
const state=signal("waiting");
host.call("plugin.entry",null).then((entry)=>state.set(entry.code+":"+entry.params.mode));
mount(()=> <Text testID="entry">{state()}</Text>);`)
	bundle, err := bundler.CompileHot(fstest.MapFS{"App.tsx": {Data: source}}, "App.tsx")
	if err != nil {
		test.Fatal(err)
	}
	render, _ := tsx.Hot("App.tsx", bundle)
	var denied []error
	app := nsgotest.StartApp(test, func(cx *core.Scope) {
		desktop.OpenWindow(cx, desktop.WindowOptions{Title: "本地开发", Width: 400, Height: 240}, func(window *core.Scope) core.Node {
			root, err := pluginruntime.MountDevelopmentWindow(
				window, "搜索本地项目…", manifest.Entry{Code: "quick", Params: map[string]string{"mode": "compact"}},
				func(scope *core.Scope) core.Node {
					for _, request := range []core.AccessRequest{
						{Permission: core.AccessClipboard},
						{Permission: core.AccessNetwork, Resource: "https://example.invalid", Method: "GET"},
						{Permission: core.AccessFS, Resource: "C:/private/file", Method: core.AccessRead},
					} {
						denied = append(denied, scope.CheckAccess(request))
					}
					return render(scope)
				},
				func(search, body core.Node) core.Node {
					return core.View{Children: []core.Node{search, body}}
				},
			)
			if err != nil {
				panic(err)
			}
			return root
		})
	}, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))
	surface := app.Surface("title:本地开发")
	surface.WaitFor("text:quick:compact", time.Second)
	for _, err := range denied {
		if !isAccessDenied(err) {
			test.Fatalf("开发模式意外授权插件能力：%v", err)
		}
	}
	if !surface.Close() {
		test.Fatal("开发窗口没有正常关闭")
	}
}
