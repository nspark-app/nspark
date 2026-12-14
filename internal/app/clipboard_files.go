package app

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/search"
)

// localFilePath 只解码拖放和剪贴板的本机文件 URL，磁盘访问留给后台任务。
// NSGo 0.5.0 的 core.FileFromURL 会同步检查文件并拒绝文件夹。
func localFilePath(raw string) (string, bool) {
	uri, err := url.Parse(raw)
	if err != nil || uri.Scheme != "file" || uri.User != nil || uri.Opaque != "" ||
		(uri.Host != "" && !strings.EqualFold(uri.Host, "localhost")) ||
		uri.RawQuery != "" || uri.ForceQuery || uri.Fragment != "" ||
		!strings.HasPrefix(uri.Path, "/") || strings.HasPrefix(uri.Path, "//") || strings.ContainsAny(uri.Path, "\\\x00") {
		return "", false
	}
	path := uri.Path
	if filepath.VolumeName(path[1:]) != "" {
		path = path[1:]
	}
	path = filepath.FromSlash(path)
	return path, filepath.IsAbs(path)
}

// clipboardFiles 保留整批选择的顺序和类型，避免截断或跳过失效项后误命中插件的数量规则。
func clipboardFiles(ctx context.Context, uris []string) []search.InputFile {
	if len(uris) == 0 || len(uris) > manifest.MaxFilesCount {
		return nil
	}
	files := make([]search.InputFile, 0, len(uris))
	for _, uri := range uris {
		if ctx.Err() != nil {
			return nil
		}
		path, ok := localFilePath(uri)
		if !ok {
			return nil
		}
		info, err := os.Stat(path)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			return nil
		}
		files = append(files, search.InputFile{Name: filepath.Base(path), Path: path, Directory: info.IsDir()})
	}
	return files
}
