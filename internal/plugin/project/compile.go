package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// 热预览读取清单时沿用开发校验限额；这些值不是正式安装配额。
const (
	previewManifestBytes   int64 = 256 << 10
	previewManifestEntries       = 4096
	previewPathBytes             = 512
	previewDepth                 = 20
)

// Compiled 是一次不打包、不执行的热预览编译结果。
type Compiled struct {
	Manifest manifest.Manifest
	Source   string
	Bundle   string
}

// CompileHot 把本地项目源入口编译为可热更新的 bundle，不写入任何文件。
//
// 只接受本轮支持的 Host API 1、NSGo 0.5.0 和无能力声明；能力声明仍由正式
// 安装流程处理，预览不授予能力。读取通过 os.Root 与 compileFS 限制，但
// 本函数不执行源 JS，也不是 OS 沙箱。
func CompileHot(ctx context.Context, directory, source string) (Compiled, error) {
	return compileHotWith(ctx, directory, source, bundler.CompileHot)
}

// CompileDevelopment 允许本地开发项目声明宿主已经实现的能力；编译不表示运行时授权。
func CompileDevelopment(ctx context.Context, directory, source string) (Compiled, error) {
	return compileHotProject(ctx, directory, source, bundler.CompileHot, capability.Supported())
}

// compileHotWith 允许本次调用显式注入编译器，便于测试不依赖真实 bundler。
func compileHotWith(
	ctx context.Context,
	directory, source string,
	compile compileFunc,
) (Compiled, error) {
	return compileHotProject(ctx, directory, source, compile, nil)
}

func compileHotProject(
	ctx context.Context,
	directory, source string,
	compile compileFunc,
	supported []string,
) (_ Compiled, retErr error) {
	if compile == nil {
		return Compiled{}, fmt.Errorf("%w: nil compiler", ErrCompile)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Compiled{}, err
	}

	projectRoot, err := cleanProjectDir(directory)
	if err != nil {
		return Compiled{}, err
	}
	sourcePath, err := canonicalSource(source)
	if err != nil {
		return Compiled{}, err
	}

	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return Compiled{}, fmt.Errorf("%w: open project root: %w", ErrInvalidTarget, err)
	}
	defer func() {
		if closeErr := root.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("%w: close project root: %w", ErrCleanup, closeErr))
		}
	}()

	manifestData, err := readManifestData(
		ctx,
		root,
		previewManifestBytes,
		previewManifestEntries,
		previewPathBytes,
		previewDepth,
	)
	if err != nil {
		return Compiled{}, err
	}
	m, err := manifest.Parse(manifestData)
	if err != nil {
		return Compiled{}, fmt.Errorf("%w: %w", ErrUnsupportedManifest, err)
	}
	// 旧版本配置不能伪装成使用本轮 NSGo 0.5.0 编译器。
	if m.Runtime.NSGo != SupportedNSGoVersion {
		return Compiled{}, fmtUnsupportedNSGo(m.Runtime.NSGo)
	}
	// 只检查声明与当前宿主的兼容性。开发窗口仍只提供显式接线的 Host 方法。
	if err := manifest.CheckCompatibility(m, manifest.Host{
		APIVersion:   SupportedHostAPIVersion,
		NSGoVersion:  SupportedNSGoVersion,
		Capabilities: supported,
	}); err != nil {
		return Compiled{}, err
	}
	if err := requireSourceEntry(root, sourcePath); err != nil {
		return Compiled{}, err
	}
	if err := ctx.Err(); err != nil {
		return Compiled{}, err
	}

	// 编译器没有公开 context 参数：这里只能保证编译前、读取和编译后检查取消，
	// 不声称可以强制打断纯 CPU 编译阶段。
	compileFileSystem := newCompileFS(ctx, root)
	bundle, compileErr := compile(compileFileSystem, sourcePath)
	fsErr := compileFileSystem.finish()
	if compileErr != nil || fsErr != nil {
		return Compiled{}, fmt.Errorf("%w: %w", ErrCompile, errors.Join(compileErr, fsErr))
	}
	if strings.TrimSpace(bundle) == "" {
		return Compiled{}, fmt.Errorf("%w: compiler produced an empty bundle", ErrCompile)
	}
	if err := ctx.Err(); err != nil {
		return Compiled{}, err
	}

	return Compiled{Manifest: m, Source: sourcePath, Bundle: bundle}, nil
}
