package app

import (
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

// TestClipboardContextMatchesImageAndFiles 验证剪贴板图片/文件按清单入口类型
// 生成上下文结果，并把输入附在搜索条目上。
func TestClipboardContextMatchesImageAndFiles(t *testing.T) {
	record := pluginSearchRecord(t, runnerTestID, true)
	record.Manifest.Entries = []manifest.Entry{
		{Code: "ocr", Title: "识别截图", Type: "img"},
		{Code: "zip", Title: "压缩文件", Type: "files", Extensions: []string{"zip"}},
	}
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
	if len(imageEntries) != 1 || imageEntries[0].ID != "plugin:"+runnerTestID+"#ocr" ||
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
