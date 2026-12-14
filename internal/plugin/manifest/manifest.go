// Package manifest 解析并校验 .nspp 插件包内的 manifest.json。
//
// 本包只处理清单的语法、结构与语义：不读取 ZIP、不执行插件、不检查入口或
// 图标文件是否真实存在，也不要求签名、证书或逐文件哈希。调用方应先使用
// archive 包完成 ZIP 条目路径预检，再把 manifest.Filename 对应条目的内容
// 交给 Parse；资源存在性由安装流水线的下一阶段负责。
package manifest

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

const (
	// Filename 是插件包内清单的固定文件名。
	Filename = "manifest.json"
	// Format 是 NSpark 插件清单的格式标识。
	Format = "nspark-plugin"
	// FormatVersion 是当前支持的清单格式版本。
	FormatVersion uint32 = 1
	// Target 是清单声明的目标产品。
	Target = "nspark"
	// EntryModeNone 表示入口执行期间不展示插件界面。
	EntryModeNone = "none"
	// MaxFilesCount 是文件入口允许匹配的最大选择数量，宿主读取时沿用同一上限。
	MaxFilesCount = 10000
)

// 清单文本与集合字段的首发边界。
//
// 这些数值是本模块的保守输入边界，用于在解析阶段拒绝明显异常的清单；
// 它们不是插件包体积、图标像素或运行时资源的最终产品限制。
const (
	minIDLength         = 3
	maxIDLength         = 128
	maxNameLength       = 128
	maxDescriptionLen   = 2048
	maxCategoryLength   = 32
	maxPathLength       = 1024
	maxKeywordLength    = 64
	maxKeywords         = 32
	maxCapabilityLength = 64
	maxCapabilities     = 64
	maxEntries          = 16
	maxEntryTitleLength = 128
	maxEntryParams      = 16
	maxParamKeyLength   = 64
	maxParamValueLength = 256
	maxExtensions       = 32
	maxExcludeLength    = 512
	maxRegexLength      = 1024
	maxExtensionLength  = 16
	maxProcesses        = 16
	maxProcessIDLength  = 64
)

// extensionPattern 约定文件入口的扩展名：小写、无点，允许数字与少数连接符。
const extensionPattern = `^[a-z0-9][a-z0-9_+-]{0,15}$`

var extensionRegexp = regexp.MustCompile(extensionPattern)

// entryCodePattern 约定包内入口 code：小写字母开头，可含数字、下划线和连字符。
const entryCodePattern = `^[a-z][a-z0-9_-]{0,63}$`

var entryCodeRegexp = regexp.MustCompile(entryCodePattern)

// idPattern 匹配小写、点分的组织/反向域名形式。
//
// 每段以字母开头，可含小写字母、数字、连字符和下划线，但不能以连字符结尾；
// 至少包含两个点分段落。下划线是否长期保留尚未定稿，这里不提前禁止。
const idPattern = `^[a-z]([a-z0-9_-]*[a-z0-9_])?(\.[a-z]([a-z0-9_-]*[a-z0-9_])?)+$`

var idRegexp = regexp.MustCompile(idPattern)

// Manifest 是 manifest.json 解析后的插件元数据。
//
// 字段只覆盖首发已明确的清单结构；多入口、平台、单例、后台任务和数据迁移
// 等尚未定稿的字段不在本类型中冻结。未知字段会被拒绝，而不是静默忽略。
// Category 是可选分类，最多 32 个 Unicode 字符；缺失保持空值，允许自定义分类。
type Manifest struct {
	Format         string   `json:"format"`
	FormatVersion  uint32   `json:"formatVersion"`
	Target         string   `json:"target"`
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	Version        string   `json:"version"`
	Entry          string   `json:"entry"`
	Description    string   `json:"description,omitempty"`
	Category       string   `json:"category,omitempty"`
	Icon           string   `json:"icon,omitempty"`
	Keywords       []string `json:"keywords,omitempty"`
	HostAPIVersion uint32   `json:"hostApiVersion"`
	Runtime        Runtime  `json:"runtime"`
	Capabilities   []string `json:"capabilities,omitempty"`
	// DataSchemaVersion 是插件持久化数据的目标 schema 版本；省略按 0 处理。
	DataSchemaVersion uint32 `json:"dataSchemaVersion,omitempty"`
	// DataMigrationEntry 指向 entries 中受控执行的数据迁移入口；普通启动路径必须隐藏并拒绝它。
	DataMigrationEntry string `json:"dataMigrationEntry,omitempty"`
	// Singleton 声明插件为单例：再次打开时聚焦已有实例，而不是创建新实例。
	// 默认 false 保持多实例；真正的实例复用由宿主按插件 ID 实现。
	Singleton bool `json:"singleton,omitempty"`
	// Entries 声明同一包内的多个功能入口；为空时整个插件作为一个入口。
	// code 在包内唯一，宿主用它生成独立搜索结果。
	Entries []Entry `json:"entries,omitempty"`
	// Processes 声明允许宿主启动的包内辅助程序；未声明的程序不可启动。
	Processes []Process `json:"processes,omitempty"`
}

// Process 描述一个可由 process.launch 或 process.query 请求的包内辅助程序。
//
// Path 和 WorkingDirectory 都是包内规范相对路径；WorkingDirectory 为空时
// 使用当前插件版本目录。参数由运行时请求传入，不写入清单。
type Process struct {
	ID               string `json:"id"`
	Path             string `json:"path"`
	WorkingDirectory string `json:"workingDirectory,omitzero"`
}

// Entry 是插件包内的一个功能入口。
//
// Type 为空或 text 表示静态文本入口；img/files/over/regex 是内容匹配入口，
// 依赖剪贴板或当前输入文本，不进入普通名称搜索。Code 稳定且包内唯一，
// 不随显示名称变化。Mode 为 none 时，入口以一次性无界面任务运行。
type Entry struct {
	Code     string   `json:"code"`
	Title    string   `json:"title"`
	Mode     string   `json:"mode,omitempty"`
	Type     string   `json:"type,omitempty"`
	Keywords []string `json:"keywords,omitempty"`
	// Params 是随入口传入插件的静态参数，例如模式或初始视图；只允许短字符串，
	// 不作为文件路径或敏感数据通道。
	Params map[string]string `json:"params,omitempty"`
	// MainPush 表示该入口参与动态搜索：静态列表不直接展示，宿主预加载隐藏
	// 会话并按输入查询结果。声明它不授予能力，运行仍受 enabled/授权约束。
	MainPush bool `json:"mainPush,omitempty"`
	// Extensions/FileType/MinLength/MaxLength 用于 files 入口；MaxLength 也用于
	// over 入口限制输入文本长度。files 扩展名不带点，目录跳过扩展名过滤。
	Extensions []string `json:"extensions,omitempty"`
	// Match 只用于 files 入口，逐项匹配文件或目录的名称，不包含父路径。
	Match string `json:"match,omitempty"`
	// Exclude 只用于 over（任意文本）入口：匹配该正则的文本不进入结果。
	Exclude string `json:"exclude,omitempty"`
	// Regex 只用于 regex 入口：文本满足该表达式时入口参与当前上下文。
	// 支持 ZTools 风格的 /表达式/标志 或裸 RE2 表达式，详见 compilePattern。
	Regex     string `json:"regex,omitempty"`
	FileType  string `json:"fileType,omitempty"`
	MinLength int    `json:"minLength,omitempty"`
	MaxLength int    `json:"maxLength,omitempty"`
}

// Runtime 描述插件对 NSGo 运行时的兼容要求。
type Runtime struct {
	// NSGo 是清单要求的精确运行时版本，使用主.次.补三段语义化版本。
	NSGo string `json:"nsgo"`
}

// Host 是调用方显式传入的宿主支持信息。
//
// 本包不内置宿主 API 版本、NSGo 版本或默认能力集合；调用方必须传入当前
// 宿主真实支持的值。CheckCompatibility 只做精确匹配，匹配成功也不代表
// 用户已授权清单声明的能力。
type Host struct {
	// APIVersion 是宿主当前支持的 Host API 版本。
	APIVersion uint32
	// NSGoVersion 是宿主当前使用的 NSGo 版本，格式与清单 runtime.nsgo 一致。
	NSGoVersion string
	// Capabilities 是宿主实际支持的能力集合。
	Capabilities []string
}

var (
	// ErrInvalidManifest 表示清单 JSON 语法、结构或字段边界不合法。
	ErrInvalidManifest = errors.New("invalid plugin manifest")
	// ErrUnsupportedFormat 表示清单声明的 format 不是 NSpark 插件格式。
	ErrUnsupportedFormat = errors.New("unsupported plugin manifest format")
	// ErrUnsupportedFormatVersion 表示清单格式版本不受支持。
	ErrUnsupportedFormatVersion = errors.New("unsupported plugin manifest format version")
	// ErrUnsupportedTarget 表示清单声明的目标产品不是 NSpark。
	ErrUnsupportedTarget = errors.New("unsupported plugin manifest target")
	// ErrInvalidID 表示插件 ID 不满足格式或无法映射为 Windows 安装目录。
	ErrInvalidID = errors.New("invalid plugin id")
	// ErrInvalidVersion 表示插件版本或 runtime.nsgo 不是严格语义化版本。
	ErrInvalidVersion = errors.New("invalid plugin version")
	// ErrInvalidPath 表示 entry 或 icon 不是规范的包内相对路径。
	ErrInvalidPath = errors.New("invalid plugin manifest path")
	// ErrIncompatibleHostAPI 表示清单要求的 Host API 版本与宿主不一致。
	ErrIncompatibleHostAPI = errors.New("incompatible host api version")
	// ErrIncompatibleNSGo 表示清单要求的 NSGo 版本与宿主不一致。
	ErrIncompatibleNSGo = errors.New("incompatible nsgo runtime version")
	// ErrUnsupportedCapability 表示清单声明的能力不在宿主支持集内。
	ErrUnsupportedCapability = errors.New("unsupported plugin capability")
	// ErrMigrationStorageRequired 表示迁移入口没有声明插件持久化能力。
	ErrMigrationStorageRequired = errors.New("plugin manifest: data migration requires plugin storage")
)

// ParseError 描述清单解析或校验失败的具体字段与原因。
//
// Field 使用清单中的 JSON 字段路径（如 "runtime.nsgo"）；整体 JSON 语法或
// 顶层结构错误时为空。Err 保留底层哨兵或解析错误，可用 errors.Is 判断
// ErrInvalidManifest、ErrInvalidID、ErrInvalidVersion、ErrInvalidPath 等类别，
// 路径错误还可用 errors.As 取出 archive.EntryError。
type ParseError struct {
	Field string
	Err   error
}

// Error 实现 error 接口。
func (e *ParseError) Error() string {
	if e.Field == "" {
		return "manifest: " + e.Err.Error()
	}

	return "manifest: field " + e.Field + ": " + e.Err.Error()
}

// Unwrap 返回底层错误，供 errors.Is/As 判断。
func (e *ParseError) Unwrap() error {
	return e.Err
}

// Parse 严格解析并校验一份 manifest.json 内容。
//
// 解析使用 encoding/json/v2 的严格语义：拒绝重复成员、未知成员、大小写
// 不精确的字段名、非法 UTF-8/Unicode、顶层值之后的额外文档。结构、必需
// 字段、ID 形态和文本边界由 jsonschema-go 声明并校验；随后再做格式标识、
// 版本、目标产品、路径和语义化版本检查。
//
// Parse 不检查 entry/icon 指向的文件是否存在，也不要求签名或哈希字段。
func Parse(data []byte) (Manifest, error) {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return Manifest{}, &ParseError{Err: invalidCause(err)}
	}

	// ID 的形态同时写在 schema 和 validateID 中。这里先做一次显式检查，让
	// 非法 ID 返回 ErrInvalidID，而不是被 schema 归为泛化的无效清单。
	if object, ok := raw.(map[string]any); ok {
		if id, ok := object["id"].(string); ok {
			if err := validateID(id); err != nil {
				return Manifest{}, &ParseError{Field: "id", Err: err}
			}
		}
	}

	schema, err := resolveManifestSchema()
	if err != nil {
		return Manifest{}, fmt.Errorf("manifest: internal schema error: %w", err)
	}
	if err := schema.Validate(raw); err != nil {
		return Manifest{}, &ParseError{Err: invalidCause(err)}
	}

	// schema 已拒绝未知成员；这里再按结构体严格解码一次，确保类型化字段与
	// JSON 数值范围一致，并避免后续把缺失值误当成合法零值。
	var m Manifest
	if err := json.Unmarshal(data, &m, json.RejectUnknownMembers(true)); err != nil {
		return Manifest{}, &ParseError{Err: invalidCause(err)}
	}
	if err := validateSemantics(m); err != nil {
		return Manifest{}, err
	}
	// 显式空数组与省略字段语义相同，统一折叠为 nil。
	// 安装记录中的清单以 omitempty 落盘，重读后为空切片差异会让恢复校验
	// 把合法版本误判为清单篡改，阻止整个安装根打开。
	if len(m.Keywords) == 0 {
		m.Keywords = nil
	}
	if len(m.Capabilities) == 0 {
		m.Capabilities = nil
	}
	if len(m.Entries) == 0 {
		m.Entries = nil
	}
	if len(m.Processes) == 0 {
		m.Processes = nil
	}
	for i := range m.Entries {
		if len(m.Entries[i].Keywords) == 0 {
			m.Entries[i].Keywords = nil
		}
		if len(m.Entries[i].Extensions) == 0 {
			m.Entries[i].Extensions = nil
		}
		if len(m.Entries[i].Params) == 0 {
			m.Entries[i].Params = nil
		}
	}

	return m, nil
}

// Clone 返回 Manifest 的深复制。
//
// 切片字段会被复制，调用方修改预览副本不会影响原清单；字符串不可变，
// 直接按值复制即可。
func (m Manifest) Clone() Manifest {
	m.Keywords = slices.Clone(m.Keywords)
	m.Capabilities = slices.Clone(m.Capabilities)
	m.Entries = slices.Clone(m.Entries)
	m.Processes = slices.Clone(m.Processes)
	for i := range m.Entries {
		m.Entries[i].Keywords = slices.Clone(m.Entries[i].Keywords)
		m.Entries[i].Extensions = slices.Clone(m.Entries[i].Extensions)
		if m.Entries[i].Params != nil {
			params := make(map[string]string, len(m.Entries[i].Params))
			for key, value := range m.Entries[i].Params {
				params[key] = value
			}
			m.Entries[i].Params = params
		}
	}

	return m
}

// IsDataMigrationEntry 报告 code 是否是清单指定的数据迁移入口。
func (m Manifest) IsDataMigrationEntry(code string) bool {
	return code != "" && code == m.DataMigrationEntry
}

// CheckCompatibility 检查清单与调用方传入的宿主支持信息是否匹配。
//
// 应传入 Parse 返回的清单。当前按临时精确匹配处理：Host API 和 NSGo 版本
// 必须完全相等，清单中的每项能力都必须在宿主支持集内。未配置的宿主版本
// 不参与匹配；能力匹配不代表用户授权。
func CheckCompatibility(m Manifest, host Host) error {
	if host.APIVersion == 0 {
		return fmt.Errorf("%w: host API version is not configured", ErrIncompatibleHostAPI)
	}
	if m.HostAPIVersion != host.APIVersion {
		return fmt.Errorf("%w: manifest requires %d, host supports %d", ErrIncompatibleHostAPI, m.HostAPIVersion, host.APIVersion)
	}
	if m.Runtime.NSGo != host.NSGoVersion {
		return fmt.Errorf("%w: manifest requires %q, host supports %q", ErrIncompatibleNSGo, m.Runtime.NSGo, host.NSGoVersion)
	}
	if len(m.Capabilities) == 0 {
		return nil
	}

	supported := make(map[string]struct{}, len(host.Capabilities))
	for _, capability := range host.Capabilities {
		supported[capability] = struct{}{}
	}
	for _, capability := range m.Capabilities {
		if _, ok := supported[capability]; !ok {
			return fmt.Errorf("%w: %q", ErrUnsupportedCapability, capability)
		}
	}

	return nil
}

// invalidCause 把底层错误包装为 ErrInvalidManifest 类别，同时保留原始错误。
func invalidCause(cause error) error {
	return fmt.Errorf("%w: %w", ErrInvalidManifest, cause)
}

// validateSemantics 在 JSON Schema 通过后检查格式标识、版本和路径语义。
func validateSemantics(m Manifest) error {
	if m.Format != Format {
		return &ParseError{Field: "format", Err: fmt.Errorf("%w: got %q, want %q", ErrUnsupportedFormat, m.Format, Format)}
	}
	if m.FormatVersion != FormatVersion {
		return &ParseError{Field: "formatVersion", Err: fmt.Errorf("%w: got %d, want %d", ErrUnsupportedFormatVersion, m.FormatVersion, FormatVersion)}
	}
	if m.Target != Target {
		return &ParseError{Field: "target", Err: fmt.Errorf("%w: got %q, want %q", ErrUnsupportedTarget, m.Target, Target)}
	}
	if err := validateID(m.ID); err != nil {
		return &ParseError{Field: "id", Err: err}
	}
	if err := validateVersion(m.Version); err != nil {
		return &ParseError{Field: "version", Err: err}
	}
	if err := validateEntry(m.Entry); err != nil {
		return &ParseError{Field: "entry", Err: err}
	}
	if m.Icon != "" {
		if err := validateIcon(m.Icon); err != nil {
			return &ParseError{Field: "icon", Err: err}
		}
	}
	if err := validateVersion(m.Runtime.NSGo); err != nil {
		return &ParseError{Field: "runtime.nsgo", Err: err}
	}
	if err := validateEntries(m.Entries); err != nil {
		return err
	}
	if err := validateDataMigrationEntry(m); err != nil {
		return err
	}
	if err := validateProcesses(m.Processes); err != nil {
		return err
	}

	return nil
}

// validateDataMigrationEntry 确认迁移入口指向一个无界面且非动态的已声明入口。
func validateDataMigrationEntry(m Manifest) error {
	if m.DataMigrationEntry == "" {
		return nil
	}
	if m.DataSchemaVersion == 0 {
		return &ParseError{Field: "dataSchemaVersion", Err: fmt.Errorf("%w: migration entry requires a non-zero schema version", ErrInvalidManifest)}
	}
	if !slices.Contains(m.Capabilities, capability.Storage) {
		return &ParseError{Field: "capabilities", Err: ErrMigrationStorageRequired}
	}
	for _, entry := range m.Entries {
		if entry.Code != m.DataMigrationEntry {
			continue
		}
		if entry.Mode != EntryModeNone || entry.MainPush {
			return &ParseError{Field: "dataMigrationEntry", Err: fmt.Errorf("%w: migration entry must use mode none and cannot use mainPush", ErrInvalidManifest)}
		}
		return nil
	}

	return &ParseError{Field: "dataMigrationEntry", Err: fmt.Errorf("%w: migration entry %q is not declared in entries", ErrInvalidManifest, m.DataMigrationEntry)}
}

// validateProcesses 检查辅助程序登记项的唯一标识与包内路径。
func validateProcesses(processes []Process) error {
	if len(processes) > maxProcesses {
		return &ParseError{Field: "processes", Err: fmt.Errorf("%w: more than %d processes", ErrInvalidManifest, maxProcesses)}
	}
	seen := make(map[string]struct{}, len(processes))
	for index, process := range processes {
		field := fmt.Sprintf("processes[%d]", index)
		if !entryCodeRegexp.MatchString(process.ID) || utf8.RuneCountInString(process.ID) > maxProcessIDLength {
			return &ParseError{Field: field + ".id", Err: fmt.Errorf("%w: invalid process id %q", ErrInvalidManifest, process.ID)}
		}
		if _, ok := seen[process.ID]; ok {
			return &ParseError{Field: field + ".id", Err: fmt.Errorf("%w: duplicate process id %q", ErrInvalidManifest, process.ID)}
		}
		seen[process.ID] = struct{}{}
		if err := validateProcessPath(process.Path, false); err != nil {
			return &ParseError{Field: field + ".path", Err: err}
		}
		if process.WorkingDirectory != "" {
			if err := validateProcessPath(process.WorkingDirectory, true); err != nil {
				return &ParseError{Field: field + ".workingDirectory", Err: err}
			}
		}
	}

	return nil
}

// validateProcessPath 检查辅助程序相关路径是包内规范相对路径。
func validateProcessPath(path string, directory bool) error {
	if path == "" || (!directory && !strings.HasSuffix(strings.ToLower(path), ".exe")) {
		return fmt.Errorf("%w: process path %q is invalid", ErrInvalidPath, path)
	}
	normalized, err := archive.NormalizePath(path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPath, err)
	}
	if normalized != path || (directory && strings.HasSuffix(path, "/")) {
		return fmt.Errorf("%w: process path %q is not a canonical package path", ErrInvalidPath, path)
	}

	return nil
}

// validateFileRules 校验 files 类型的名称、扩展名、文件/目录类型与数量范围。
func validateFileRules(entry Entry) error {
	if entry.Match != "" {
		if _, err := compilePattern(entry.Match); err != nil {
			return fmt.Errorf("%w: invalid match: %w", ErrInvalidManifest, err)
		}
	}
	if len(entry.Extensions) > maxExtensions {
		return fmt.Errorf("%w: more than %d extensions", ErrInvalidManifest, maxExtensions)
	}
	seen := make(map[string]struct{}, len(entry.Extensions))
	for _, extension := range entry.Extensions {
		if !extensionRegexp.MatchString(extension) {
			return fmt.Errorf("%w: invalid extension %q", ErrInvalidManifest, extension)
		}
		if _, ok := seen[extension]; ok {
			return fmt.Errorf("%w: duplicate extension %q", ErrInvalidManifest, extension)
		}
		seen[extension] = struct{}{}
	}
	if entry.FileType != "" && entry.FileType != "file" && entry.FileType != "directory" {
		return fmt.Errorf("%w: invalid fileType %q", ErrInvalidManifest, entry.FileType)
	}
	if entry.MinLength < 0 || entry.MaxLength < 0 ||
		entry.MinLength > MaxFilesCount || entry.MaxLength > MaxFilesCount {
		return fmt.Errorf("%w: file count out of range", ErrInvalidManifest)
	}
	if entry.MinLength > 0 && entry.MaxLength > 0 && entry.MaxLength < entry.MinLength {
		return fmt.Errorf("%w: maxLength is below minLength", ErrInvalidManifest)
	}

	return nil
}

// validateEntries 检查多入口的 code 唯一性、标题与当前支持的静态文本类型。
func validateEntries(entries []Entry) error {
	if len(entries) > maxEntries {
		return &ParseError{Field: "entries", Err: fmt.Errorf("%w: more than %d entries", ErrInvalidManifest, maxEntries)}
	}
	seen := make(map[string]struct{}, len(entries))
	for index, entry := range entries {
		field := fmt.Sprintf("entries[%d]", index)
		if !entryCodeRegexp.MatchString(entry.Code) {
			return &ParseError{Field: field + ".code", Err: fmt.Errorf("%w: invalid entry code %q", ErrInvalidManifest, entry.Code)}
		}
		if _, ok := seen[entry.Code]; ok {
			return &ParseError{Field: field + ".code", Err: fmt.Errorf("%w: duplicate entry code %q", ErrInvalidManifest, entry.Code)}
		}
		seen[entry.Code] = struct{}{}
		title := strings.TrimSpace(entry.Title)
		if title == "" || utf8.RuneCountInString(title) > maxEntryTitleLength {
			return &ParseError{Field: field + ".title", Err: fmt.Errorf("%w: entry title is empty or too long", ErrInvalidManifest)}
		}
		if entry.Mode != "" && entry.Mode != EntryModeNone {
			return &ParseError{Field: field + ".mode", Err: fmt.Errorf("%w: unsupported entry mode %q", ErrInvalidManifest, entry.Mode)}
		}
		if entry.Mode == EntryModeNone && entry.MainPush {
			return &ParseError{Field: field + ".mode", Err: fmt.Errorf("%w: none mode cannot be combined with mainPush", ErrInvalidManifest)}
		}
		switch entry.Type {
		case "", "text", "img", "files", "over", "regex":
		default:
			return &ParseError{Field: field + ".type", Err: fmt.Errorf("%w: unsupported entry type %q", ErrInvalidManifest, entry.Type)}
		}
		if entry.Type != "files" {
			if len(entry.Extensions) > 0 || entry.Match != "" || entry.FileType != "" ||
				entry.MinLength != 0 || entry.MaxLength != 0 && entry.Type != "over" {
				return &ParseError{Field: field, Err: fmt.Errorf("%w: file rules require type files", ErrInvalidManifest)}
			}
		} else if err := validateFileRules(entry); err != nil {
			return &ParseError{Field: field, Err: err}
		}
		if entry.Type != "over" && entry.Exclude != "" {
			return &ParseError{Field: field + ".exclude", Err: fmt.Errorf("%w: exclude requires type over", ErrInvalidManifest)}
		}
		if entry.Type == "over" && len(entry.Exclude) > maxExcludeLength {
			return &ParseError{Field: field + ".exclude", Err: fmt.Errorf("%w: exclude is too long", ErrInvalidManifest)}
		}
		if entry.Type == "over" && entry.Exclude != "" {
			// 安装阶段即拒绝无效排除表达式，避免入口静默失去匹配能力。
			if _, err := compilePattern(entry.Exclude); err != nil {
				return &ParseError{Field: field + ".exclude", Err: fmt.Errorf("%w: invalid exclude: %w", ErrInvalidManifest, err)}
			}
		}
		if entry.Type != "regex" && entry.Regex != "" {
			return &ParseError{Field: field + ".regex", Err: fmt.Errorf("%w: regex requires type regex", ErrInvalidManifest)}
		}
		if entry.Type == "regex" {
			if strings.TrimSpace(entry.Regex) == "" || utf8.RuneCountInString(entry.Regex) > maxRegexLength {
				return &ParseError{Field: field + ".regex", Err: fmt.Errorf("%w: regex is empty or too long", ErrInvalidManifest)}
			}
			if _, err := compilePattern(entry.Regex); err != nil {
				return &ParseError{Field: field + ".regex", Err: fmt.Errorf("%w: invalid regex: %w", ErrInvalidManifest, err)}
			}
		}
		if len(entry.Params) > maxEntryParams {
			return &ParseError{Field: field + ".params", Err: fmt.Errorf("%w: more than %d params", ErrInvalidManifest, maxEntryParams)}
		}
		for key, value := range entry.Params {
			if strings.TrimSpace(key) == "" || len(key) > maxParamKeyLength ||
				utf8.RuneCountInString(value) > maxParamValueLength {
				return &ParseError{Field: field + ".params", Err: fmt.Errorf("%w: invalid param %q", ErrInvalidManifest, key)}
			}
		}
	}
	return nil
}

// ValidID 报告 id 是否满足插件 ID 形态且可安全映射为安装目录名。
//
// 供宿主在按插件 ID 推导数据目录等路径前复用同一校验，避免另行猜测规则。
func ValidID(id string) bool {
	return validateID(id) == nil
}

// validateID 检查插件 ID 形态，并确认其可安全映射为 Windows 安装目录。
func validateID(id string) error {
	if len(id) < minIDLength || len(id) > maxIDLength || !idRegexp.MatchString(id) {
		return fmt.Errorf("%w: %q must be lowercase dot-separated organization/reverse-domain form", ErrInvalidID, id)
	}

	// 复用 archive 的 Windows 路径规则，拒绝保留设备名等可映射性冲突。
	normalized, err := archive.NormalizePath(id)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidID, err)
	}
	if normalized != id {
		return fmt.Errorf("%w: %q does not map to a Windows directory name", ErrInvalidID, id)
	}

	return nil
}

// validateVersion 检查严格主.次.补三段语义化版本，允许预发布和构建元数据。
func validateVersion(version string) error {
	if !isStrictSemver(version) {
		return fmt.Errorf("%w: %q must be MAJOR.MINOR.PATCH without leading v", ErrInvalidVersion, version)
	}

	return nil
}

// isStrictSemver 判断版本是否是不带 v 的三段语义化版本。
//
// x/mod/semver 的输入要求带 v，且接受 v1、v1.2 等简写；因此这里先确认原始
// 值不带 v、核心部分恰为三段数字，再临时加 v 交给 semver 校验完整语法。
func isStrictSemver(version string) bool {
	if version == "" || version[0] == 'v' || version[0] == 'V' {
		return false
	}

	core := version
	if i := strings.IndexAny(core, "-+"); i >= 0 {
		core = core[:i]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}

	return semver.IsValid("v" + version)
}

// validateEntry 检查入口是规范、安全的包内相对 .js 文件路径。
func validateEntry(entry string) error {
	if entry == "" || strings.HasSuffix(entry, "/") {
		return fmt.Errorf("%w: entry %q must be a relative .js file path", ErrInvalidPath, entry)
	}
	if !strings.HasSuffix(entry, ".js") {
		return fmt.Errorf("%w: entry %q must end with .js", ErrInvalidPath, entry)
	}

	normalized, err := archive.NormalizePath(entry)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPath, err)
	}
	if normalized != entry {
		return fmt.Errorf("%w: entry %q is not a canonical package path", ErrInvalidPath, entry)
	}

	return nil
}

// validateIcon 检查图标是规范的包内文件路径；存在性由安装下一层检查。
func validateIcon(icon string) error {
	if strings.HasSuffix(icon, "/") {
		return fmt.Errorf("%w: icon %q must be a file path, not a directory", ErrInvalidPath, icon)
	}

	normalized, err := archive.NormalizePath(icon)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPath, err)
	}
	if normalized != icon {
		return fmt.Errorf("%w: icon %q is not a canonical package path", ErrInvalidPath, icon)
	}

	return nil
}

// resolveManifestSchema 只构建并解析一次清单 schema。
var resolveManifestSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return buildManifestSchema().Resolve(nil)
})

// FileInfo 仅传递文件或目录的名称和类型，不包含父路径。
type FileInfo struct {
	Name        string
	IsDirectory bool
}

// MatchesImage 报告入口是否接收当前图片上下文。
func (e Entry) MatchesImage(hasImage bool) bool {
	return e.Type == "img" && !e.MainPush && hasImage
}

// MatchesFiles 报告入口是否接收当前文件上下文，语义与 ZTools files 规则一致。
//
// 每一项都必须满足类型和名称规则，目录跳过扩展名过滤；
// 数量默认 1..10000。未声明 files 类型时返回 false。
func (e Entry) MatchesFiles(files []FileInfo) bool {
	if e.Type != "files" || e.MainPush || len(files) == 0 {
		return false
	}
	minLength := e.MinLength
	if minLength <= 0 {
		minLength = 1
	}
	maxLength := e.MaxLength
	if maxLength <= 0 {
		maxLength = MaxFilesCount
	}
	if len(files) < minLength || len(files) > maxLength {
		return false
	}
	var namePattern *regexp.Regexp
	if e.Match != "" {
		var err error
		namePattern, err = compilePattern(e.Match)
		if err != nil {
			return false
		}
	}
	for _, file := range files {
		switch e.FileType {
		case "file":
			if file.IsDirectory {
				return false
			}
		case "directory":
			if !file.IsDirectory {
				return false
			}
		}
		if len(e.Extensions) > 0 && !file.IsDirectory {
			extension := ""
			if index := strings.LastIndexByte(file.Name, '.'); index >= 0 && index < len(file.Name)-1 {
				extension = strings.ToLower(file.Name[index+1:])
			}
			if !slices.Contains(e.Extensions, extension) {
				return false
			}
		}
		if namePattern != nil && !namePattern.MatchString(file.Name) {
			return false
		}
	}

	return true
}

// MatchesText 报告 over 入口是否接收当前文本上下文。
//
// exclude 是可选的排除正则；无效表达式按不匹配处理，失败关闭。
func (e Entry) MatchesText(text string) bool {
	if e.Type != "over" || e.MainPush || strings.TrimSpace(text) == "" {
		return false
	}
	if e.MaxLength > 0 && utf8.RuneCountInString(text) > e.MaxLength {
		return false
	}
	if e.Exclude == "" {
		return true
	}
	pattern, err := compilePattern(e.Exclude)
	if err != nil {
		return false
	}

	return !pattern.MatchString(text)
}

// MatchesRegex 报告 regex 入口是否接收当前文本上下文。
//
// 表达式无效、文本为空或入口声明了 mainPush 时返回 false，失败关闭。
func (e Entry) MatchesRegex(text string) bool {
	if e.Type != "regex" || e.MainPush || strings.TrimSpace(text) == "" {
		return false
	}
	pattern, err := compilePattern(e.Regex)
	if err != nil {
		return false
	}

	return pattern.MatchString(text)
}
