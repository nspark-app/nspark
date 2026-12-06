package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
)

// canonicalSource 校验打包源入口是根内规范相对路径。
func canonicalSource(raw string) (string, error) {
	if raw == "" {
		raw = DefaultSource
	}
	if raw == "." || strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: %q must be a file path", ErrInvalidSource, raw)
	}

	normalized, err := archive.NormalizePath(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidSource, err)
	}
	if normalized != raw {
		return "", fmt.Errorf("%w: %q is not a canonical package path", ErrInvalidSource, raw)
	}

	return normalized, nil
}

// canonicalResource 校验显式资源是根内规范相对路径。
func canonicalResource(raw string) (string, error) {
	if raw == "" || raw == "." {
		return "", fmt.Errorf("%w: %q is not a file or directory", ErrInvalidResource, raw)
	}

	normalized, err := archive.NormalizePath(raw)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidResource, err)
	}
	if normalized != raw {
		return "", fmt.Errorf("%w: %q is not a canonical package path", ErrInvalidResource, raw)
	}

	return normalized, nil
}

// localizeLogical 把逻辑路径映射为 os.Root 接受的本地相对路径。
func localizeLogical(logical string) (string, error) {
	local, err := filepath.Localize(logical)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("path %q is not local", logical)
	}

	return local, nil
}

// statNoLinks 逐段检查路径并拒绝符号链接，返回最终文件信息。
//
// os.Root 已把访问约束在根内；这里的逐段 Lstat 额外要求每段都不是链接，
// 实际打开文件后调用方还会再次确认句柄是普通文件。该检查不消除同一用户下
// 并发替换的 TOCTOU，也不构成 OS 沙箱。
func statNoLinks(root *os.Root, logical string) (fs.FileInfo, error) {
	if logical == "." {
		return root.Stat(".")
	}
	if _, err := canonicalExistingPath(logical); err != nil {
		return nil, err
	}

	segments := strings.Split(logical, "/")
	current := ""
	var info fs.FileInfo
	for i, segment := range segments {
		current = path.Join(current, segment)
		local, err := localizeLogical(current)
		if err != nil {
			return nil, fmt.Errorf("%w: %q: %w", ErrUnsafePath, current, err)
		}

		info, err = root.Lstat(local)
		if err != nil {
			return nil, err
		}
		if isLinkOrReparse(info) {
			return nil, fmt.Errorf("%w: %q is a link or reparse point", ErrUnsafePath, current)
		}
		if i < len(segments)-1 && !info.IsDir() {
			return nil, fmt.Errorf("%w: %q is not a directory", ErrUnsafePath, current)
		}
	}

	return info, nil
}

// canonicalExistingPath 确认路径是规范逻辑路径，不访问文件系统。
func canonicalExistingPath(logical string) (string, error) {
	normalized, err := archive.NormalizePath(logical)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnsafePath, err)
	}
	if normalized != logical {
		return "", fmt.Errorf("%w: %q is not canonical", ErrUnsafePath, logical)
	}

	return normalized, nil
}

// openNoLinks 打开根内普通文件，并再次确认打开的句柄不是链接或特殊文件。
func openNoLinks(root *os.Root, logical string) (*os.File, fs.FileInfo, error) {
	info, err := statNoLinks(root, logical)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%w: %q is not a regular file", ErrUnsafePath, logical)
	}

	local, err := localizeLogical(logical)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %q: %w", ErrUnsafePath, logical, err)
	}
	file, err := root.Open(local)
	if err != nil {
		return nil, nil, err
	}

	opened, err := file.Stat()
	if err != nil {
		return nil, nil, errors.Join(err, file.Close())
	}
	if isLinkOrReparse(opened) || !opened.Mode().IsRegular() {
		return nil, nil, errors.Join(
			fmt.Errorf("%w: %q changed to a non-regular file", ErrUnsafePath, logical),
			file.Close(),
		)
	}

	return file, opened, nil
}

// requireNoLinkComponents 逐段拒绝绝对路径中已存在组件的符号链接。
//
// 该检查只覆盖调用时已存在的组件；目标文件通常尚不存在。它降低通过链接
// 把创建、输出或项目根指向其他目录的风险，但不消除同一用户随后并发替换
// 组件造成的 TOCTOU，也不构成 OS 沙箱。
func requireNoLinkComponents(abs string) error {
	volume := filepath.VolumeName(abs)
	rest := strings.TrimLeft(strings.TrimPrefix(abs, volume), `/\`)

	current := volume + string(filepath.Separator)
	for segment := range strings.SplitSeq(rest, string(filepath.Separator)) {
		if segment == "" {
			continue
		}
		current = filepath.Join(current, segment)

		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			// 更深的组件同样不存在，无需继续。
			return nil
		}
		if err != nil {
			return fmt.Errorf("stat %q: %w", current, err)
		}
		if isLinkOrReparse(info) {
			return fmt.Errorf("%q is a link or reparse point", current)
		}
	}

	return nil
}

// pathDepth 返回逻辑路径的层级数，顶层文件为 1。
func pathDepth(logical string) int {
	if logical == "" {
		return 0
	}

	return strings.Count(logical, "/") + 1
}
