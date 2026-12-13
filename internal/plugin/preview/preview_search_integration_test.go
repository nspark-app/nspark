package preview

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
)

// TestPreviewTitleSearchBridge 验证真实预览搜索、能力隔离、HMR 和窗口清理。
func TestPreviewTitleSearchBridge(t *testing.T) {
	files := fstest.MapFS{
		"App.tsx": {Data: []byte(`import {cleanup, host, mount, signal, Text, View} from "nsgo";
import {Sibling} from "./sibling";
const query = signal(""), submit = signal(""), status = signal("waiting");
const hostAvailable = host.available();
const offQuery = host.on("titleSearch.query", event => query.set(event.query));
const offSubmit = host.on("titleSearch.submit", event => submit.set(event.query));
cleanup(() => {offQuery(); offSubmit();});
const read = async () => status.set(JSON.stringify(await host.call("titleSearch.read", {version:1})));
host.call("titleSearch.configure", {version:1, placeholder:"搜索预览…"}).then(read);
mount(() => <View>
 <Text testID="query">{"query:" + query()}</Text><Text testID="submit">{"submit:" + submit()}</Text>
 <Text testID="host-available">{String(hostAvailable)}</Text>
 <Text testID="status">{status()}</Text>
 <Text testID="set-text" onPress={() => host.call("titleSearch.setText", {version:1,text:"程序设置"}).then(read)}>set</Text>
 <Text testID="private" onPress={() => host.call("fixture-private", {}).catch(e => status.set(e.code))}>private</Text>
 <Sibling/>
</View>);`)},
		"sibling.tsx": {Data: []byte(`import {Text} from "nsgo"; export function Sibling(){return <Text testID="sibling">sibling v1</Text>;}`)},
	}
	compile := func() (string, error) { return bundler.CompileHot(files, "App.tsx") }
	bundle, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	render, update := tsx.Hot("App.tsx", bundle)
	var bodyScope *core.Scope
	var capabilityErrors []error
	var unknownHostErr error
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		parentHost := core.NewHost()
		parentHost.Handle("fixture-private", func(*core.HostCall) { t.Error("unknown method reached parent Host") })
		cx.ProvideHost(parentHost)
		desktop.OpenWindow(cx, desktop.WindowOptions{Title: "预览搜索", Width: 480, Height: 320}, func(window *core.Scope) core.Node {
			root, err := pluginruntime.MountPreviewWindow(
				window,
				"搜索预览…",
				func(scope *core.Scope) core.Node {
					bodyScope = scope
					for _, request := range []core.AccessRequest{
						{Permission: core.AccessClipboard},
						{Permission: core.AccessNetwork, Resource: "https://example.invalid/image.png", Method: "GET"},
						{Permission: core.AccessFS, Resource: "C:/private/file.png", Method: core.AccessRead},
					} {
						capabilityErrors = append(capabilityErrors, scope.CheckAccess(request))
					}
					scope.CallHost("fixture-private", nil, func(_ any, err error) { unknownHostErr = err })
					return render(scope)
				},
				func(search, body core.Node) core.Node {
					return core.View{TestID: "integration-root", Children: []core.Node{search, body}}
				},
			)
			if err != nil {
				panic(err)
			}
			return root
		})
	}, nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))

	surface := app.Surface("title:预览搜索")
	surface.WaitFor("id:status", time.Second)
	if got := surface.Find("id:host-available").Text; got != "true" {
		t.Fatalf("host.available() = %q, want true for the restricted preview Host", got)
	}
	inputID := surface.Find("id:preview-title-search").ID
	surface.Type("id:preview-title-search", "  query  ")
	surface.WaitFor("text:query:query", time.Second)
	surface.Submit("id:preview-title-search")
	surface.Find("text:submit:query")
	surface.Press("id:set-text")
	surface.WaitUntil(time.Second, func() bool {
		return strings.Contains(surface.Find("id:status").Text, `"text":"程序设置"`)
	})
	if got := surface.Find("id:preview-title-search"); got.ID != inputID || got.Text != "程序设置" {
		t.Fatalf("setText result = %q/%v, want 程序设置/%v", got.Text, got.ID, inputID)
	}
	var state struct {
		Placeholder string `json:"placeholder"`
	}
	if err := json.Unmarshal([]byte(surface.Find("id:status").Text), &state); err != nil || state.Placeholder != "搜索预览…" {
		t.Fatalf("configure/read state = %+v, error %v", state, err)
	}
	for i, err := range capabilityErrors {
		if !isAccessDenied(err) {
			t.Fatalf("capability request %d error = %v, want access denied", i, err)
		}
	}
	surface.WaitUntil(time.Second, func() bool { return unknownHostErr != nil })
	var denied *core.Error
	if !errors.As(unknownHostErr, &denied) || denied.Code != core.CodeAccessDenied || denied.Resource != "fixture-private" {
		t.Fatalf("unknown Host call error = %v", unknownHostErr)
	}

	files["sibling.tsx"] = &fstest.MapFile{Data: []byte(`import {Text} from "nsgo"; export function Sibling(){return <Text testID="sibling">sibling v2</Text>;}`)}
	next, err := compile()
	if err != nil {
		t.Fatal(err)
	}
	surface.Post(func() { update(next) })
	surface.Settle()
	surface.Find("text:sibling v2")
	if got := surface.Find("id:preview-title-search"); got.ID != inputID || got.Text != "程序设置" {
		t.Fatalf("unrelated HMR changed search input: %q/%v", got.Text, got.ID)
	}

	// 编译失败不产生可提交的新 bundle；窗口仍保持刚才成功更新的界面。
	files["sibling.tsx"] = &fstest.MapFile{Data: []byte(`export function Sibling( {`)}
	if _, err := compile(); err == nil {
		t.Fatal("invalid source unexpectedly compiled")
	}
	surface.Find("text:sibling v2")

	if !surface.Close() {
		t.Fatal("preview surface did not close")
	}
	if !bodyScope.Disposed() {
		t.Fatal("preview body scope survived window close")
	}
}

func isAccessDenied(err error) bool {
	var accessError *core.Error
	return errors.As(err, &accessError) && accessError.Code == core.CodeAccessDenied
}
