package app

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"golang.org/x/image/bmp"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
)

// 使用真实启动器和清单匹配，只替换插件会话，检查传给运行器的入口参数。
func TestLauncherPasteToPlugin(test *testing.T) {
	directory := test.TempDir()
	path := filepath.Join(directory, "文档 #1.custom")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		test.Fatal(err)
	}
	var bitmap bytes.Buffer
	if err := bmp.Encode(&bitmap, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		test.Fatal(err)
	}
	for _, scenario := range []struct {
		code  string
		query string
		event core.PasteEvent
	}{
		{code: "text", event: core.PasteEvent{Text: "  原文\r\n保留  "}},
		{code: "image", query: "图片", event: core.PasteEvent{
			Text: "附带文本", Files: []core.PastedFile{{MIME: "image/bmp", Data: bitmap.Bytes()}},
		}},
		{code: "files", query: "文件", event: core.PasteEvent{
			Text: "附带路径", URIs: []string{clipboardTestURI(path), clipboardTestURI(directory)},
		}},
	} {
		test.Run(scenario.code, func(test *testing.T) {
			record := pluginSearchRecord(test, runnerTestID, true)
			record.Manifest.Entries = []manifest.Entry{
				{Code: "text", Title: "处理文本", Type: "over"},
				{Code: "image", Title: "处理图片", Type: "img"},
				{Code: "files", Title: "处理文件", Type: "files", MinLength: 2, MaxLength: 2},
				{Code: "only", Title: "仅文件", Type: "files", FileType: "file"},
			}
			opened := make(chan fakePluginEntryUpdate, 1)
			harness := startDetachHarnessWithSettings(test, func(_ *core.Scope, host *launcherHost) {
				host.settings.Plugins.State = func() installflow.State {
					return installflow.State{Records: []catalog.Record{record}}
				}
				host.app.pluginLookup = func(id string) (catalog.Record, bool) { return record, id == runnerTestID }
				host.app.pluginSessions = func(ctx context.Context, _, _ string) (pluginSession, error) {
					code, _ := ctx.Value(entryCodeContextKey{}).(string)
					input, _ := ctx.Value(entryInputContextKey{}).(*pluginruntime.EntryInput)
					opened <- fakePluginEntryUpdate{code: code, input: input}
					return newFakePluginSession("已打开"), nil
				}
			})
			surface := windowSurfaces(harness.app)[0]
			const field = "id:launcher-query"
			if scenario.query != "" {
				surface.Type(field, scenario.query)
			}
			surface.Paste(field, scenario.event)
			surface.WaitFor("id:launcher-results >> role:option", 2*time.Second)
			if surface.Find(field).Text != scenario.query || surface.Exists(`role:option "仅文件"`) {
				test.Fatal("粘贴改变了筛选词或把目录误判为文件")
			}
			surface.Submit(field)
			surface.WaitFor("id:fake-plugin", 2*time.Second)
			entry := <-opened
			if entry.code != scenario.code || entry.input == nil {
				test.Fatalf("错误的插件入口 %q 或缺少输入", entry.code)
			}
			input := entry.input
			if scenario.code != "text" && input.Text != "" {
				test.Fatal("附带文本不应传给文件或图片入口")
			}
			switch scenario.code {
			case "text":
				if input.Text != scenario.event.Text {
					test.Fatal("插件未收到完整原文")
				}
			case "files":
				if len(input.Files) != 2 || input.Files[0].Path != path || input.Files[0].Directory ||
					input.Files[1].Path != directory || !input.Files[1].Directory {
					test.Fatal("插件收到的文件和目录不完整")
				}
			case "image":
				pixels, err := png.Decode(bytes.NewReader(input.ImagePNG))
				if err != nil || pixels.Bounds() != image.Rect(0, 0, 3, 2) {
					test.Fatal("插件未收到正确的 PNG")
				}
			}
		})
	}
}

func TestClipboardPasteSupersedesPendingReads(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("模拟剪贴板回调顺序，不读取系统剪贴板")
	}
	harness := startDetachHarness(test)
	surface := windowSurfaces(harness.app)[0]
	const field = "id:launcher-query"
	var pending context.Context
	harness.app.Post(func() {
		pending = harness.host.beginClipboardRead()
		harness.host.publishClipboard(pending, launcherClipboard{Text: "旧内容"})
		harness.host.pasteClipboard(core.PasteEvent{Text: "新内容"})
	})
	harness.app.Settle()
	if pending.Err() == nil || surface.Find("id:launcher-clipboard-text-value").Text != "新内容" {
		test.Fatal("旧回调覆盖了手动粘贴")
	}
	surface.Key("Escape")
	if surface.Exists("id:launcher-clipboard-text") || !surface.Exists(field) {
		test.Fatal("退出粘贴态时没有回到搜索框")
	}
	harness.app.Post(func() { pending = harness.host.beginClipboardRead() })
	harness.app.Settle()
	if surface.Exists("id:launcher-clipboard-empty") || surface.Exists("id:launcher-results") {
		test.Fatal("读取完成前提前显示了空提示或旧结果")
	}
	surface.Key("Escape")
	if pending.Err() == nil {
		test.Fatal("Esc 未取消未完成的粘贴")
	}
	harness.app.Post(func() {
		pending = harness.host.beginClipboardRead()
		harness.host.current.panel.Hide()
	})
	harness.app.Settle()
	if pending.Err() == nil {
		test.Fatal("隐藏未取消未完成的粘贴")
	}
}

func TestClipboardPasteAfterAutoRead(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("使用无头剪贴板模拟文件选择")
	}
	directory := test.TempDir()
	harness := startDetachHarness(test)
	harness.app.Post(harness.host.watchClipboard)
	harness.app.Settle()
	var observed bool
	harness.app.Post(func() { observed = harness.host.clipboardCountKnown })
	harness.app.Settle()
	if !observed {
		test.Fatal("启动时没有读取剪贴板序号")
	}
	surface := windowSurfaces(harness.app)[0]
	harness.app.ClipboardFiles = []string{clipboardTestURI(directory)}
	harness.app.ClipboardChangeCount++
	harness.app.Post(func() {
		harness.host.autoPaste = func() time.Duration { return time.Minute }
		harness.host.current.panel.Hide()
	})
	harness.app.Settle()
	harness.app.Post(harness.host.focus)
	surface.WaitFor("id:launcher-clipboard-file", 2*time.Second)
	if surface.Find("id:launcher-clipboard-file-name").Text != filepath.Base(directory) {
		test.Fatal("自动粘贴丢失目录")
	}
	surface.Paste("id:launcher-query", core.PasteEvent{Text: "替换目录"})
	if surface.Exists("id:launcher-clipboard-file") || surface.Find("id:launcher-clipboard-text-value").Text != "替换目录" {
		test.Fatal("手动粘贴没有替换自动带入的目录")
	}
	harness.app.Post(func() {
		harness.host.lastClipboardChange = time.Now().Add(-2 * time.Minute)
		harness.host.current.panel.Hide()
	})
	harness.app.Settle()
	harness.app.Post(harness.host.focus)
	surface.WaitFor("id:launcher-query", time.Second)
	if surface.Exists("id:launcher-clipboard-file") || surface.Exists("id:launcher-clipboard-text") {
		test.Fatal("超出自动粘贴时间窗的旧剪贴板仍被带入")
	}
}

func TestClipboardPNGValidation(test *testing.T) {
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		test.Fatal(err)
	}
	if got := clipboardPNG(test.Context(), data.Bytes()); !bytes.Equal(got, data.Bytes()) {
		test.Fatal("有效 PNG 未保留原始数据")
	}
	var bitmap bytes.Buffer
	if err := bmp.Encode(&bitmap, image.NewRGBA(image.Rect(0, 0, 3, 2))); err != nil {
		test.Fatal(err)
	}
	binary.LittleEndian.PutUint32(bitmap.Bytes()[18:], 1<<24)
	for _, invalid := range [][]byte{nil, []byte("bad"), data.Bytes()[:data.Len()-12], bitmap.Bytes()} {
		if clipboardPNG(test.Context(), invalid) != nil {
			test.Fatal("接受了损坏或超限的剪贴板图片")
		}
	}
}
