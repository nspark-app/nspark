package launcher

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// 使用原生输入和选区通知，只向已绑定的回调提供测试文本，避免读写用户剪贴板。
func TestNativeQueryPasteSelection(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生输入框")
	}
	var paste func(core.PasteEvent)
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		view := state{
			editing:     core.NewSignal(scope, ""),
			composition: core.NewSignal(scope, core.Composition{}),
			opts:        Options{PasteClipboard: func(core.PasteEvent) { test.Error("已有输入时不应进入粘贴态") }},
		}
		field := core.Input{
			TestID: "query", AutoFocus: true, Ref: &core.Ref{},
			Value: view.editing.Get, OnChange: view.editing.Set, OnCompositionChange: view.composition.Set,
		}
		view.bindPaste(&field)
		paste = field.OnPaste
		return field
	})
	const field = "id:query"
	app.Type(field, "abc")
	app.Key("ctrl+home")
	app.Key("shift+right")
	app.Post(func() { paste(core.PasteEvent{Text: "新🌟"}) })
	app.WaitUntil(2*time.Second, func() bool { return app.Find(field).Text == "新🌟bc" })
	app.Type(field, "!")
	if got := app.Find(field).Text; got != "新🌟!bc" {
		test.Fatalf("原生粘贴后继续输入得到 %q", got)
	}
}
