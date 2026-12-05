// Package archive 提供 .nspark ZIP 包在安装前的路径预检与安全解包。
//
// 本包负责逻辑路径规范化、重复/大小写及文件-子路径冲突检查、符号链接和
// 特殊文件模式检查，以及受调用方限额约束的 ZIP 读取与解包。它不解析
// manifest、不执行包内代码，也不提供签名或密码学来源认证。
package archive

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ErrorCode 是预检失败的结构化原因码，便于上层映射为用户可读说明。
type ErrorCode string

const (
	// CodeEmptyPath 表示 ZIP 条目名为空。
	CodeEmptyPath ErrorCode = "empty_path"
	// CodeAbsolutePath 表示条目使用绝对路径。
	CodeAbsolutePath ErrorCode = "absolute_path"
	// CodeUNCPath 表示条目使用 UNC 路径。
	CodeUNCPath ErrorCode = "unc_path"
	// CodeDrivePath 表示条目以 Windows 盘符开头。
	CodeDrivePath ErrorCode = "drive_path"
	// CodeBackslashSeparator 表示条目包含反斜杠分隔符。
	CodeBackslashSeparator ErrorCode = "backslash_separator"
	// CodeEmptySegment 表示条目包含空路径段。
	CodeEmptySegment ErrorCode = "empty_segment"
	// CodeDotSegment 表示条目包含 "." 路径段。
	CodeDotSegment ErrorCode = "dot_segment"
	// CodeParentSegment 表示条目包含 ".." 路径段。
	CodeParentSegment ErrorCode = "parent_segment"
	// CodeTrailingSpaceOrDot 表示路径段以空格或点结尾。
	CodeTrailingSpaceOrDot ErrorCode = "trailing_space_or_dot"
	// CodeReservedName 表示路径段是 Windows 保留设备名。
	CodeReservedName ErrorCode = "reserved_device_name"
	// CodeInvalidCharacter 表示路径包含控制字符、非法 UTF-8 或 Windows 非法字符。
	CodeInvalidCharacter ErrorCode = "invalid_character"
	// CodeSymlink 表示条目声明为符号链接。
	CodeSymlink ErrorCode = "symlink_entry"
	// CodeSpecialFile 表示条目是设备、管道、套接字等特殊文件。
	CodeSpecialFile ErrorCode = "special_file_entry"
	// CodeDuplicatePath 表示规范化后存在完全重复的条目。
	CodeDuplicatePath ErrorCode = "duplicate_path"
	// CodeCaseCollision 表示规范化后存在 Windows 大小写不敏感冲突。
	CodeCaseCollision ErrorCode = "case_collision"
	// CodePathTypeConflict 表示文件路径与其子路径发生冲突。
	CodePathTypeConflict ErrorCode = "path_type_conflict"
)

var (
	// ErrInvalidPath 表示条目路径无法安全映射为暂存根内的逻辑路径。
	ErrInvalidPath = errors.New("invalid archive path")
	// ErrUnsafeMode 表示条目声明了不支持的符号链接或特殊文件类型。
	ErrUnsafeMode = errors.New("unsafe archive entry mode")
	// ErrDuplicatePath 表示条目路径重复或存在大小写不敏感冲突。
	ErrDuplicatePath = errors.New("duplicate archive entry path")
	// ErrPathTypeConflict 表示文件路径与其子路径无法同时映射到文件系统。
	ErrPathTypeConflict = errors.New("archive entry path type conflict")
)

// EntryError 描述单个 ZIP 条目的预检失败。
type EntryError struct {
	Code            ErrorCode // 结构化原因码
	Entry           string    // 原始 ZIP 条目名
	Path            string    // 已得到的规范化路径；无法规范化时为空
	ConflictingPath string    // 路径类型冲突时与之冲突的规范化路径
}

// Error 实现 error 接口。
func (e *EntryError) Error() string {
	if e.ConflictingPath != "" {
		return fmt.Sprintf("archive: entry %q (normalized %q) conflicts with %q: %s", e.Entry, e.Path, e.ConflictingPath, e.Code)
	}
	if e.Path != "" && e.Path != e.Entry {
		return fmt.Sprintf("archive: entry %q (normalized %q): %s", e.Entry, e.Path, e.Code)
	}

	return fmt.Sprintf("archive: entry %q: %s", e.Entry, e.Code)
}

// Unwrap 将原因码映射到稳定的错误类别，供 errors.Is 判断。
func (e *EntryError) Unwrap() error {
	switch e.Code {
	case CodeSymlink, CodeSpecialFile:
		return ErrUnsafeMode
	case CodeDuplicatePath, CodeCaseCollision:
		return ErrDuplicatePath
	case CodePathTypeConflict:
		return ErrPathTypeConflict
	default:
		return ErrInvalidPath
	}
}

func newEntryError(code ErrorCode, entry, path string) *EntryError {
	return &EntryError{Code: code, Entry: entry, Path: path}
}

func newPathTypeConflictError(entry, path, conflict string) *EntryError {
	return &EntryError{Code: CodePathTypeConflict, Entry: entry, Path: path, ConflictingPath: conflict}
}

// reservedNames 是 Windows 保留设备名，匹配时不区分大小写。
//
// Windows 还把上标数字 ¹、²、³ 识别为 1、2、3，因此 COM¹/COM²/COM³ 与
// LPT¹/LPT²/LPT³ 也属于保留设备名。这里的匹配依赖 strings.ToUpper，它只是
// Windows 大小写折叠的近似，并不等价于完整的 Unicode 大小写折叠。
var reservedNames = map[string]struct{}{
	"CON":     {},
	"PRN":     {},
	"AUX":     {},
	"NUL":     {},
	"CLOCK$":  {},
	"CONIN$":  {},
	"CONOUT$": {},
	"COM1":    {},
	"COM2":    {},
	"COM3":    {},
	"COM4":    {},
	"COM5":    {},
	"COM6":    {},
	"COM7":    {},
	"COM8":    {},
	"COM9":    {},
	"COM¹":    {},
	"COM²":    {},
	"COM³":    {},
	"LPT1":    {},
	"LPT2":    {},
	"LPT3":    {},
	"LPT4":    {},
	"LPT5":    {},
	"LPT6":    {},
	"LPT7":    {},
	"LPT8":    {},
	"LPT9":    {},
	"LPT¹":    {},
	"LPT²":    {},
	"LPT³":    {},
}

// invalidWindowsChars 是 Windows 文件名中不允许出现的字符。
const invalidWindowsChars = `<>:"|?*`

// NormalizePath 将 ZIP 条目名转换为以 "/" 分隔、不以 "/" 开头或结尾的逻辑路径。
//
// ZIP 规范使用 "/" 作为分隔符；单个结尾 "/" 表示目录条目，规范化后会被移除。
// 函数拒绝绝对路径、盘符、UNC、反斜杠、空路径段、"."/".." 段、Windows
// 保留设备名、以空格或点结尾的段，以及控制字符、非法 UTF-8 和 Windows
// 非法字符。
func NormalizePath(name string) (string, error) {
	if name == "" {
		return "", newEntryError(CodeEmptyPath, name, "")
	}

	// UNC 与绝对路径先于分隔符扫描判断，才能返回更具体的原因码。
	if strings.HasPrefix(name, `\\`) || strings.HasPrefix(name, "//") {
		return "", newEntryError(CodeUNCPath, name, "")
	}
	if strings.HasPrefix(name, "/") {
		return "", newEntryError(CodeAbsolutePath, name, "")
	}
	if hasDrivePrefix(name) {
		return "", newEntryError(CodeDrivePath, name, "")
	}

	// 非 UTF-8 名称无法可靠映射到 Windows 文件系统。
	if !utf8.ValidString(name) {
		return "", newEntryError(CodeInvalidCharacter, name, "")
	}

	// 反斜杠和控制字符在 Windows 上无法可靠映射。
	for _, r := range name {
		if r == '\\' {
			return "", newEntryError(CodeBackslashSeparator, name, "")
		}
		if r < 0x20 || r == 0x7f {
			return "", newEntryError(CodeInvalidCharacter, name, "")
		}
	}

	// 单个结尾 "/" 表示目录条目，规范化后移除。
	path := strings.TrimSuffix(name, "/")
	if path == "" {
		return "", newEntryError(CodeEmptyPath, name, "")
	}

	segments := strings.Split(path, "/")
	for _, segment := range segments {
		switch segment {
		case "":
			return "", newEntryError(CodeEmptySegment, name, "")
		case ".":
			return "", newEntryError(CodeDotSegment, name, "")
		case "..":
			return "", newEntryError(CodeParentSegment, name, "")
		}

		// Windows 会忽略结尾的空格和点，可能与其他条目产生不可控映射。
		if strings.HasSuffix(segment, " ") || strings.HasSuffix(segment, ".") {
			return "", newEntryError(CodeTrailingSpaceOrDot, name, "")
		}
		if isReservedName(segment) {
			return "", newEntryError(CodeReservedName, name, "")
		}
		if strings.ContainsAny(segment, invalidWindowsChars) {
			return "", newEntryError(CodeInvalidCharacter, name, "")
		}
	}

	return strings.Join(segments, "/"), nil
}

// hasDrivePrefix 判断名称是否以 Windows 盘符（如 "C:"）开头。
func hasDrivePrefix(name string) bool {
	if len(name) < 2 || name[1] != ':' {
		return false
	}

	c := name[0]
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// isReservedName 判断单个路径段是否为 Windows 保留设备名。
// 保留名同样适用于带扩展名的形式，例如 "CON.txt"；扩展名前的尾随空格
// 也一并忽略，避免 "CON .txt" 之类的变体绕过检查。
func isReservedName(segment string) bool {
	base, _, _ := strings.Cut(segment, ".")
	base = strings.TrimRight(base, " .")
	_, ok := reservedNames[strings.ToUpper(base)]

	return ok
}
