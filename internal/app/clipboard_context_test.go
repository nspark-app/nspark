package app

import (
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

// 剪贴板不变时，插件禁用、升级和卸载也应刷新可选入口。
func TestClipboardContextTracksInstalledEntries(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("使用无头粘贴事件和安装快照")
	}
	record := pluginSearchRecord(test, runnerTestID, true)
	record.Manifest.Entries = []manifest.Entry{{Code: "process", Title: "处理原文", Type: "over"}}
	var state *core.Signal[*installflow.State]
	harness := startDetachHarnessWithSettings(test, func(scope *core.Scope, host *launcherHost) {
		state = core.NewSignal(scope, &installflow.State{Records: []catalog.Record{record.Clone()}})
		host.settings.Plugins.State = func() installflow.State { return *state.Get() }
	})
	surface := windowSurfaces(harness.app)[0]
	surface.Paste("id:launcher-query", core.PasteEvent{Text: "匹配原文"})
	surface.WaitFor("role:option 处理原文", time.Second)
	publish := func(records ...catalog.Record) {
		harness.app.Post(func() { state.Set(&installflow.State{Records: records}) })
		harness.app.Settle()
		if !surface.Exists("id:launcher-clipboard-text") {
			test.Fatal("安装快照更新清除了当前粘贴内容")
		}
	}
	record.Enabled = false
	publish(record.Clone())
	if !surface.Exists("id:launcher-clipboard-empty") || surface.Exists("role:option 处理原文") {
		test.Fatal("禁用后仍可选择旧入口")
	}
	record.Enabled = true
	record.Manifest.Entries[0] = manifest.Entry{Code: "process", Title: "新版处理", Type: "regex", Regex: "^匹配"}
	publish(record.Clone())
	surface.WaitFor("role:option 新版处理", time.Second)
	record.Manifest.Entries[0].Regex = "^不匹配"
	publish(record.Clone())
	surface.WaitFor("id:launcher-clipboard-empty", time.Second)
	record.Manifest.Entries[0].Regex = "^匹配"
	publish(record.Clone())
	surface.WaitFor("role:option 新版处理", time.Second)
	publish()
	surface.WaitFor("id:launcher-clipboard-empty", time.Second)
}

// TestClipboardContextMatchesImageAndFiles 验证剪贴板图片/文件按清单入口类型
// 生成上下文结果，并把输入附在搜索条目上。
func TestClipboardContextMatchesImageAndFiles(t *testing.T) {
	record := pluginSearchRecord(t, runnerTestID, true)
	record.Manifest.Entries = []manifest.Entry{
		{Code: "ocr", Title: "识别截图", Type: "img", Mode: manifest.EntryModeNone},
		{Code: "migrate", Title: "数据迁移", Type: "img", Mode: manifest.EntryModeNone},
		{Code: "zip", Title: "压缩文件", Type: "files", Extensions: []string{"zip"}, Match: `^[ab]\.`},
	}
	record.Manifest.DataSchemaVersion = 1
	record.Manifest.DataMigrationEntry = "migrate"
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.settings.Plugins.State = func() installflow.State {
			return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}
		}
	})

	var imageEntries []search.Entry
	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{ImagePNG: []byte{1, 2}})
		imageEntries = h.host.app.contextEntries()
	})
	h.app.Settle()
	if len(imageEntries) != 1 || imageEntries[0].ID != "plugin:"+runnerTestID+"#ocr" || !imageEntries[0].RunWithoutUI ||
		imageEntries[0].Input == nil || len(imageEntries[0].Input.ImagePNG) != 2 {
		t.Fatalf("图片上下文入口 = %+v", imageEntries)
	}

	var fileEntries []search.Entry
	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{Files: []search.InputFile{
			{Name: "a.zip", Path: "C:/a.zip"},
			{Name: "b.txt", Path: "C:/b.txt"},
		}})
		fileEntries = h.host.app.contextEntries()
	})
	h.app.Settle()
	if len(fileEntries) != 0 {
		t.Fatalf("含不匹配扩展名的文件仍生成入口：%+v", fileEntries)
	}

	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{Files: []search.InputFile{
			{Name: "other.zip", Path: "C:/a.zip/other.zip"},
		}})
		fileEntries = h.host.app.contextEntries()
	})
	h.app.Settle()
	if len(fileEntries) != 0 {
		t.Fatalf("名称不匹配的文件仍生成入口：%+v", fileEntries)
	}

	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{Files: []search.InputFile{
			{Name: "a.zip", Path: "C:/a.zip"},
			{Name: "b.ZIP", Path: "C:/b.ZIP"},
		}})
		fileEntries = h.host.app.contextEntries()
	})
	h.app.Settle()
	if len(fileEntries) != 1 || fileEntries[0].ID != "plugin:"+runnerTestID+"#zip" {
		t.Fatalf("文件上下文入口 = %+v", fileEntries)
	}
	if !slices.EqualFunc(fileEntries[0].Input.Files, []string{"a.zip", "b.ZIP"}, func(file search.InputFile, name string) bool { return file.Name == name }) {
		t.Fatalf("文件输入被改写：%+v", fileEntries[0].Input.Files)
	}
}

// TestClipboardContextMatchesRegexAndOver 验证 regex/over 入口按剪贴板文字匹配，
// 并在没有剪贴板上下文时按当前查询文本匹配。
func TestClipboardContextMatchesRegexAndOver(t *testing.T) {
	record := pluginSearchRecord(t, runnerTestID, true)
	record.Manifest.Entries = []manifest.Entry{
		{Code: "url", Title: "打开网址", Type: "regex", Regex: `/^https?:\/\//i`, Mode: manifest.EntryModeNone},
		{Code: "text", Title: "处理文本", Type: "over", Exclude: `/password/i`},
		{Code: "migrate", Title: "数据迁移", Type: "over", Mode: manifest.EntryModeNone},
	}
	record.Manifest.DataSchemaVersion = 1
	record.Manifest.DataMigrationEntry = "migrate"
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.settings.Plugins.State = func() installflow.State {
			return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{record}}
		}
	})

	var contextEntries []search.Entry
	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{Text: "HTTPS://example.com"})
		contextEntries = h.host.app.contextEntries()
	})
	h.app.Settle()
	if len(contextEntries) != 2 {
		t.Fatalf("剪贴板文字上下文入口 = %+v", contextEntries)
	}
	for _, entry := range contextEntries {
		if entry.Input == nil || entry.Input.Text != "HTTPS://example.com" {
			t.Fatalf("上下文入口未携带剪贴板文字：%+v", entry.Input)
		}
		if entry.ID == "plugin:"+runnerTestID+"#url" && !entry.RunWithoutUI {
			t.Fatalf("剪贴板匹配丢失无界面入口模式：%+v", entry)
		}
	}

	var queryEntries []search.Entry
	var suppressed []search.Entry
	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{})
		queryEntries = h.host.queryEntries("https://example.com")
		h.host.setClipboardContext(launcherClipboard{Text: "不是网址"})
		suppressed = h.host.queryEntries("https://example.com")
	})
	h.app.Settle()
	if len(queryEntries) != 2 || !queryEntries[0].RunWithoutUI || queryEntries[0].Input == nil ||
		queryEntries[0].Input.Text != "https://example.com" {
		t.Fatalf("查询文字匹配入口 = %+v", queryEntries)
	}
	if len(suppressed) != 0 {
		t.Fatalf("存在剪贴板文字时仍按查询重复匹配：%+v", suppressed)
	}
}

// TestClipboardPreviewIncludesText 验证文字剪贴板也生成搜索栏预览。
func TestClipboardPreviewIncludesText(t *testing.T) {
	h := startDetachHarnessWithSettings(t, nil)
	var preview *search.Input
	h.app.Post(func() {
		h.host.setClipboardContext(launcherClipboard{Text: "报告当前是否处于剪贴板…"})
		preview = h.host.clipboardPreview()
	})
	h.app.Settle()
	if preview == nil || preview.Text == "" {
		t.Fatalf("文字预览 = %+v", preview)
	}
}
