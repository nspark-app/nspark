package preview

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/project"
)

const (
	// previewPollInterval 用轮询避免为开发预览引入额外文件监听依赖。
	previewPollInterval = 250 * time.Millisecond
	// 监视预算只约束开发预览，不是正式插件配额。
	maxWatchedFiles = 8192
	maxWatchDepth   = 20
	// 文本源文件额外计算内容摘要，避免相同大小和粗粒度 mtime 掩盖一次保存。
	maxDigestBytes int64 = 1 << 20
)

// fileStamp 是判断文件是否变化的轻量快照。
//
// 文本源文件带内容摘要；资源文件只用大小和 mtime，避免每轮读取大文件。
type fileStamp struct {
	size    int64
	modTime int64
	digest  uint64
}

type projectSnapshot map[string]fileStamp

// compileProjectFunc 与 project.CompileHot 的调用形状一致，便于测试注入。
type compileProjectFunc func(context.Context, string, string) (project.Compiled, error)

// watch 轮询项目文件，变化后重新热编译并交给 onChange；ctx 取消时退出。
func watch(
	ctx context.Context,
	directory, source string,
	compile compileProjectFunc,
	onChange func(project.Compiled),
	onError func(error),
	interval time.Duration,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if compile == nil {
		return errors.New("preview: nil compiler")
	}
	if interval <= 0 {
		interval = previewPollInterval
	}

	last, err := scanProject(directory)
	if err != nil {
		return fmt.Errorf("扫描项目失败: %w", err)
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	var lastScanError string
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}

		next, err := scanProject(directory)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// 扫描错误每轮都会重复；只在文本变化时上报，避免刷屏。
			if message := err.Error(); message != lastScanError {
				lastScanError = message
				onError(fmt.Errorf("扫描项目失败: %w", err))
			}
			continue
		}
		lastScanError = ""
		if maps.Equal(last, next) {
			continue
		}
		// 先记录快照，编译期间的新变化会在下一轮再次触发。
		last = next

		compileCtx, cancel := context.WithTimeout(ctx, initialCompileTimeout)
		compiled, compileErr := compile(compileCtx, directory, source)
		cancel()
		if compileErr != nil {
			if ctx.Err() != nil {
				return nil
			}
			onError(compileErr)
			continue
		}

		onChange(compiled)
	}
}

// scanProject 返回受监视文件的轻量快照。
//
// 文本文件额外读取有界内容计算摘要，资源文件只读元数据；跳过常见依赖/
// 构建目录、链接和不在白名单内的扩展名。该扫描用于开发期变化检测，不是
// 安全边界。
func scanProject(directory string) (projectSnapshot, error) {
	if strings.TrimSpace(directory) == "" {
		return nil, errors.New("项目目录不能为空")
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	snapshot := make(projectSnapshot)
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == "." {
			return nil
		}
		// tsconfig 只影响编辑器，不参与插件 bundle 编译。
		if entry.Name() == "tsconfig.json" || entry.Name() == "jsconfig.json" {
			return nil
		}
		if entry.IsDir() {
			if excludedWatchDir(entry.Name()) {
				return fs.SkipDir
			}
			if strings.Count(filepath.ToSlash(path), "/") >= maxWatchDepth {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if !watchedFile(entry.Name()) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if len(snapshot) >= maxWatchedFiles {
			return fmt.Errorf("项目内受监视文件超过 %d 个", maxWatchedFiles)
		}

		stamp := fileStamp{
			size:    info.Size(),
			modTime: info.ModTime().UnixNano(),
		}
		if watchedTextFile(entry.Name()) && info.Size() <= maxDigestBytes {
			digest, err := fileDigest(root, path)
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil
				}
				return err
			}
			stamp.digest = digest
		}

		snapshot[filepath.ToSlash(path)] = stamp
		return nil
	})
	if err != nil {
		return nil, err
	}

	return snapshot, nil
}

// fileDigest 读取有界文本内容并返回快速摘要；超过上限的文件不计算摘要。
func fileDigest(root *os.Root, path string) (uint64, error) {
	file, err := root.Open(filepath.FromSlash(path))
	if err != nil {
		return 0, err
	}
	defer file.Close()

	hash := fnv.New64a()
	written, err := io.Copy(hash, io.LimitReader(file, maxDigestBytes+1))
	if err != nil {
		return 0, err
	}
	if written > maxDigestBytes {
		return 0, nil
	}

	return hash.Sum64(), nil
}

// excludedWatchDir 跳过通常不参与插件源码的依赖、构建和 IDE 目录。
func excludedWatchDir(name string) bool {
	switch name {
	case ".git", ".idea", ".vscode", ".nsgo", "node_modules", "dist", "build", "coverage", ".cache":
		return true
	default:
		return false
	}
}

// watchedFile 只监视可能进入 TSX bundle 的源码、清单和资源文件。
func watchedFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs",
		".json", ".yaml", ".yml", ".css",
		".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico",
		".woff", ".woff2", ".ttf", ".otf", ".wasm":
		return true
	default:
		return false
	}
}

// watchedTextFile 返回需要内容摘要的文本类文件。
func watchedTextFile(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".tsx", ".ts", ".jsx", ".js", ".mjs", ".cjs", ".json", ".yaml", ".yml", ".css":
		return true
	default:
		return false
	}
}
