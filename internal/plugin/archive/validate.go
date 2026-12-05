package archive

import (
	"archive/zip"
	"io/fs"
	"strings"
)

// ValidateEntries 对已打开 ZIP 的中央目录条目做路径与文件模式预检。
//
// 它检查条目名、路径冲突与文件模式，不读取条目内容，也不施加条目数、解压
// 大小、压缩比等资源限制；这些限制属于后续安全解包阶段。返回的错误总是
// *EntryError，可用 errors.Is 判断对应错误类别。
func ValidateEntries(entries []*zip.File) error {
	seen := make(map[string]string, len(entries))
	filePaths := make(map[string]string, len(entries))
	descendants := make(map[string]string, len(entries))

	for _, entry := range entries {
		if entry == nil {
			continue
		}

		logical, err := NormalizePath(entry.Name)
		if err != nil {
			return err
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

		for _, ancestor := range pathAncestors(key) {
			if conflict, ok := filePaths[ancestor]; ok {
				return newPathTypeConflictError(entry.Name, logical, conflict)
			}
		}
		if !mode.IsDir() {
			if conflict, ok := descendants[key]; ok {
				return newPathTypeConflictError(entry.Name, logical, conflict)
			}
		}

		seen[key] = logical
		if !mode.IsDir() {
			filePaths[key] = logical
		}
		for _, ancestor := range pathAncestors(key) {
			if _, ok := descendants[ancestor]; !ok {
				descendants[ancestor] = logical
			}
		}
	}

	return nil
}

// pathAncestors 返回规范化路径的全部父路径（不含自身），输入使用路径冲突键。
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
