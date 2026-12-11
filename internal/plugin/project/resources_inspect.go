package project

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// ResourceInfo 描述一个将被打进 .nspp 的成员，供开发者工具展示。
type ResourceInfo struct {
	// Name 是包内规范路径。
	Name string
	// Size 是收集时看到的声明字节数；生成文件按实际内容长度。
	Size int64
	// Generated 表示清单、bundle 等由工具生成，而不是从项目复制。
	Generated bool
}

// InspectResources 解析项目清单与资源规则，返回将要打包的成员列表。
//
// 不编译 TSX、不写包、不执行代码；只做与 Pack 相同的路径、冲突和大小检查。
// 需要编译产物时无法列出 bundle 的最终大小，因此只报告源入口占位。
func InspectResources(ctx context.Context, directory string, options PackOptions) (manifest.Manifest, []ResourceInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, nil, err
	}
	if err := validatePackPolicy(options.Policy); err != nil {
		return manifest.Manifest{}, nil, err
	}

	projectRoot, err := cleanProjectDir(directory)
	if err != nil {
		return manifest.Manifest{}, nil, err
	}
	source, err := canonicalSource(options.Source)
	if err != nil {
		return manifest.Manifest{}, nil, err
	}
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return manifest.Manifest{}, nil, fmt.Errorf("%w: open project root: %w", ErrInvalidTarget, err)
	}
	defer root.Close()

	manifestData, err := readManifestData(ctx, root, options.Policy.ManifestBytes,
		options.Policy.Limits.Entries, options.Policy.Limits.PathBytes, options.Policy.Limits.Depth)
	if err != nil {
		return manifest.Manifest{}, nil, err
	}
	m, err := manifest.Parse(manifestData)
	if err != nil {
		return manifest.Manifest{}, nil, fmt.Errorf("%w: %w", ErrUnsupportedManifest, err)
	}
	if m.Runtime.NSGo != SupportedNSGoVersion {
		return manifest.Manifest{}, nil, fmtUnsupportedNSGo(m.Runtime.NSGo)
	}
	if err := requireSourceEntry(root, source); err != nil {
		return manifest.Manifest{}, nil, err
	}

	// 用空 bundle 占位，复用同一套成员收集与冲突检查；不执行编译器。
	files, err := collectPackageFiles(ctx, root, m, manifestData, "", options.Resources, options.Policy.Limits)
	if err != nil {
		return manifest.Manifest{}, nil, err
	}
	infos := make([]ResourceInfo, 0, len(files))
	for _, file := range files {
		generated := file.name == manifest.Filename || file.name == m.Entry
		size := file.size
		if file.data != nil {
			size = int64(len(file.data))
		}
		infos = append(infos, ResourceInfo{Name: file.name, Size: size, Generated: generated})
	}
	slices.SortFunc(infos, func(a, b ResourceInfo) int { return strings.Compare(a.Name, b.Name) })

	return m.Clone(), infos, nil
}

// FormatResourceList 把资源列表转换为稳定文本，供命令行输出。
func FormatResourceList(infos []ResourceInfo) string {
	var b strings.Builder
	for _, info := range infos {
		kind := "资源"
		if info.Generated {
			kind = "生成"
		}
		fmt.Fprintf(&b, "%-4s %8d  %s\n", kind, info.Size, info.Name)
	}
	return b.String()
}
