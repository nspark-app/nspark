package app

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

func clipboardTestURI(path string) string {
	return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
}

func TestClipboardFilesPreserveWholeSelection(test *testing.T) {
	directory := test.TempDir()
	path := filepath.Join(directory, "报告 #1%.custom")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		test.Fatal(err)
	}
	fileURI, directoryURI := clipboardTestURI(path), clipboardTestURI(directory)
	want := []search.InputFile{
		{Name: filepath.Base(directory), Path: directory, Directory: true},
		{Name: filepath.Base(path), Path: path},
	}
	if got := clipboardFiles(test.Context(), []string{directoryURI, fileURI}); !slices.Equal(got, want) {
		test.Fatalf("文件夹和文件未按原顺序保留，得到 %+v", got)
	}
	for _, invalid := range []string{
		clipboardTestURI(filepath.Join(directory, "missing")), "https://example.com/file", "file:relative",
		fileURI + "?query", fileURI + "#fragment", "file://remote/share/file", "file:////remote/share/file",
	} {
		if got := clipboardFiles(test.Context(), []string{fileURI, invalid}); len(got) != 0 {
			test.Fatal("无效选择不能作为单文件匹配")
		}
	}
	ctx, cancel := context.WithCancel(test.Context())
	cancel()
	if got := clipboardFiles(ctx, []string{directoryURI}); len(got) != 0 {
		test.Fatal("已取消的请求仍返回文件夹")
	}
	if got := clipboardFiles(test.Context(), slices.Repeat([]string{fileURI}, 257)); len(got) != 257 {
		test.Fatalf("文件数量被截断为 %d", len(got))
	}
	if got := clipboardFiles(test.Context(), slices.Repeat([]string{fileURI}, manifest.MaxFilesCount+1)); len(got) != 0 {
		test.Fatal("超过清单上限时仍返回了部分文件")
	}
}
