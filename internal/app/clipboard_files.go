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

// fileURLPath 只解码原生文件 URL，磁盘访问留给后台任务。
// NSGo 0.5.0 的 core.FileFromURL 会同步检查文件并拒绝文件夹。
func fileURLPath(raw string, allowShare bool) (string, bool) {
	uri, err := url.Parse(raw)
	if err != nil || uri.Scheme != "file" || uri.User != nil || uri.Opaque != "" ||
		uri.RawQuery != "" || uri.ForceQuery || uri.Fragment != "" ||
		!strings.HasPrefix(uri.Path, "/") || strings.HasPrefix(uri.Path, "//") || strings.ContainsAny(uri.Path, "\\\x00") {
		return "", false
	}
	// 文件管理器把共享路径拆成主机和共享名，安装包的拖放仍限本机。
	if uri.Host != "" && !strings.EqualFold(uri.Host, "localhost") {
		if !allowShare || uri.Host == "." || uri.Host == ".." || strings.ContainsAny(uri.Host, ":?\\/\x00") {
			return "", false
		}
		share, _, _ := strings.Cut(uri.Path[1:], "/")
		if share == "" || share == "." || share == ".." || strings.Contains(share, ":") {
			return "", false
		}
		path := filepath.FromSlash("//" + uri.Host + uri.Path)
		return path, filepath.VolumeName(path) != "" && filepath.IsAbs(path)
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
		path, ok := fileURLPath(uri, true)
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
