package archive

import (
	"archive/zip"
	"context"
	"io/fs"
	"strings"
)

// ValidateEntries 对已打开 ZIP 的中央目录条目做路径与文件模式预检。
//
// 该函数保留给不需要资源策略的调用方；Open 使用内部带上下文和路径限额的
// validateEntries。
//
// 它检查条目名、路径冲突、Windows 大小写歧义与文件模式，不读取条目内容，
// 也不施加条目数、解压大小、压缩比等资源限制；这些限制属于 Open 阶段。
// 返回的错误总是 *EntryError，可用 errors.Is 判断对应错误类别。
//
// 除显式目录条目外，文件路径隐含的父目录也参与大小写冲突检查：例如
// "Assets/" 与 "assets/icon.png" 会被拒绝，避免 Windows 在隐式创建父目录
// 时产生大小写不一致的同一目录。
func ValidateEntries(entries []*zip.File) error {
	maxInt := int(^uint(0) >> 1)
	return validateEntries(context.Background(), entries, maxInt, maxInt)
}

// validateEntries 在建立冲突索引前限制路径大小、深度并检查取消。
func validateEntries(ctx context.Context, entries []*zip.File, pathBytes, depth int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	seen := make(map[string]string, len(entries))
	filePaths := make(map[string]string, len(entries))
	dirPaths := make(map[string]string, len(entries))
	descendants := make(map[string]string, len(entries))

	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry == nil {
			continue
		}

		logical, err := NormalizePath(entry.Name)
		if err != nil {
			return err
		}
		if len(logical) > pathBytes {
			return &LimitError{Limit: "path_bytes", Value: uint64(len(logical)), Max: uint64(pathBytes)}
		}
		if entryDepth := pathDepth(logical); entryDepth > depth {
			return &LimitError{Limit: "depth", Value: uint64(entryDepth), Max: uint64(depth)}
		}

		mode := entry.Mode()
		if err := validateEntryMode(entry.Name, logical, mode); err != nil {
			return err
		}

		// Windows 文件系统大小写不敏感，用大写形式作为冲突键更接近其语义。
		key := strings.ToUpper(logical)
		if previous, ok := seen[key]; ok {
			code := CodeCaseCollision
			if previous == logical {
				code = CodeDuplicatePath
			}

			return newEntryError(code, entry.Name, logical)
		}

		// 显式目录和隐式父目录使用同一张表；同一目录的不同大小写会造成
		// Windows 上不可预测的落盘名称。
		for _, ancestor := range pathAncestors(logical) {
			if err := ctx.Err(); err != nil {
				return err
			}
			ancestorKey := strings.ToUpper(ancestor)
			if conflict, ok := filePaths[ancestorKey]; ok {
				return newPathTypeConflictError(entry.Name, logical, conflict)
			}
			if existing, ok := dirPaths[ancestorKey]; ok {
				if existing != ancestor {
					return newEntryError(CodeCaseCollision, entry.Name, logical)
				}
			} else {
				dirPaths[ancestorKey] = ancestor
			}
		}

		if mode.IsDir() {
			if existing, ok := dirPaths[key]; ok && existing != logical {
				return newEntryError(CodeCaseCollision, entry.Name, logical)
			}
			dirPaths[key] = logical
		} else {
			if conflict, ok := descendants[key]; ok {
				return newPathTypeConflictError(entry.Name, logical, conflict)
			}
			filePaths[key] = logical
		}

		seen[key] = logical
		for _, ancestor := range pathAncestors(logical) {
			if err := ctx.Err(); err != nil {
				return err
			}
			ancestorKey := strings.ToUpper(ancestor)
			if _, ok := descendants[ancestorKey]; !ok {
				descendants[ancestorKey] = logical
			}
		}
	}

	return nil
}

// pathAncestors 返回规范化路径的全部父路径（不含自身），保留原始大小写。
func pathAncestors(path string) []string {
	var ancestors []string
	for i := range path {
		if path[i] == '/' {
			ancestors = append(ancestors, path[:i])
		}
	}

	return ancestors
}

// validateEntryMode 拒绝符号链接和设备、管道、套接字等特殊文件。
// 目录和普通文件（含未声明模式的条目）允许通过。
func validateEntryMode(name, logical string, mode fs.FileMode) error {
	if mode&fs.ModeSymlink != 0 {
		return newEntryError(CodeSymlink, name, logical)
	}

	switch mode & fs.ModeType {
	case 0, fs.ModeDir:
		return nil
	default:
		return newEntryError(CodeSpecialFile, name, logical)
	}
}
