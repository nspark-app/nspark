// Package catalog 管理已安装插件的静态记录与内存快照。
//
// 本包只处理记录 JSON 的严格解析/编码、路径身份校验和内存快照的读写；不访问
// 网络、不读取安装目录、不执行插件，也不授予能力。安装提交与恢复由 install
// 包负责，这里只提供可被其依赖的纯数据层。
package catalog

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// RecordFormatVersion 是当前支持的安装记录格式版本。
	RecordFormatVersion uint32 = 1
	// SourceLocal 表示记录来源为调用方提供的本地插件包。
	SourceLocal = "local"
	// SourceOfficial 表示记录来源为官方市场目录登记的 GitHub 仓库。
	SourceOfficial = "official"
	// SourceThirdParty 表示记录来源为第三方市场发现的 GitHub 仓库。
	SourceThirdParty = "third-party"
)

// 记录字段的首发边界。
//
// 这些数值是本模块的保守输入上限，用于拒绝明显异常的元数据；它们不是插件
// 包体积、版本数量或用户数据的最终产品限制。
const (
	transactionIDLength  = 26
	maxDirectoryLength   = 256 // id(128) + "/versions/" + version(64) + "-" + tx(26) 的上界
	maxSourceKindLength  = 64
	maxSourceNameLength  = 255 // 单个文件名按 Unicode 码点的保守上限
	minIDLength          = 3
	maxIDLength          = 128
	maxVersionLength     = 64
	base32TransactionSet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
)

// idPattern 与 manifest 的插件 ID 形态保持一致：小写、点分的组织/反向域名形式。
// 记录级最终仍以 manifest.Parse 的校验结果为准，这里只用于独立调用
// VersionDirectory 时的路径身份检查。
const idPattern = `^[a-z]([a-z0-9_-]*[a-z0-9_])?(\.[a-z]([a-z0-9_-]*[a-z0-9_])?)+$`

var idRegexp = regexp.MustCompile(idPattern)

// sourceRepositoryRegexp 只接受 GitHub owner/repository 形式，不接受 URL 或路径。
var sourceRepositoryRegexp = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)

var (
	// ErrInvalidRecord 表示记录 JSON 语法、结构或字段类型不合法。
	ErrInvalidRecord = errors.New("catalog: invalid record")
	// ErrUnsupportedFormatVersion 表示记录格式版本不是当前支持版本。
	ErrUnsupportedFormatVersion = errors.New("catalog: unsupported record format version")
	// ErrInvalidTransactionID 表示事务 ID 不是 26 位大写 Base32 文本。
	ErrInvalidTransactionID = errors.New("catalog: invalid transaction id")
	// ErrUnsupportedSource 表示记录来源类型不是已知的来源类型。
	ErrUnsupportedSource = errors.New("catalog: unsupported source kind")
	// ErrInvalidSourceName 表示来源名称不是单个本地包文件名。
	ErrInvalidSourceName = errors.New("catalog: invalid source name")
	// ErrInvalidDirectory 表示版本目录与插件 ID/版本/事务 ID 不匹配。
	ErrInvalidDirectory = errors.New("catalog: invalid version directory")
	// ErrDuplicateID 表示同一份候选快照出现重复插件 ID。
	ErrDuplicateID = errors.New("catalog: duplicate plugin id")

	// errNilCatalog 表示在 nil Catalog 上执行修改操作。
	errNilCatalog = errors.New("catalog: nil catalog")
)

// Source 描述插件安装包的来源。
//
// 本地来源的 Name 是调用方提供的单个包文件名；市场来源的 Name 是 GitHub
// owner/repository 标识。两者都不保存绝对路径、URL 或本地目录信息。
type Source struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Record 是一条已安装插件的静态记录。
//
// Directory 是安装根内的规范相对版本目录，必须恰好由插件 ID、版本和事务 ID
// 构成；它不能来自任意保存路径。Record 不含启用状态以外的运行时信息。
type Record struct {
	FormatVersion uint32            `json:"formatVersion"`
	TransactionID string            `json:"transactionId"`
	Directory     string            `json:"directory"`
	Enabled       bool              `json:"enabled"`
	Source        Source            `json:"source"`
	Manifest      manifest.Manifest `json:"manifest"`
}

// Clone 返回 Record 的深复制。
//
// Manifest 的切片字段会被复制，调用方修改返回值不会影响原记录。
func (record Record) Clone() Record {
	record.Manifest = record.Manifest.Clone()

	return record
}

// Parse 严格解析并校验一份安装记录 JSON。
//
// JSON 使用 encoding/json/v2 的严格语义：拒绝重复成员、未知成员、大小写不
// 精确的字段名、非法 UTF-8 和额外文档。记录结构由 jsonschema-go 校验，
// 内嵌清单交给 manifest.Parse 复用其结构与语义验证；随后再检查记录版本、
// 来源、事务 ID 以及目录与清单身份的一致性。
func Parse(data []byte) (Record, error) {
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}

	schema, err := resolveRecordSchema()
	if err != nil {
		return Record{}, fmt.Errorf("catalog: internal schema error: %w", err)
	}
	if err := schema.Validate(raw); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}

	// schema 已拒绝未知成员；这里再按结构体严格解码，确保类型化字段与 JSON
	// 数值范围一致。manifest 保持原始字节，交给 manifest.Parse 统一验证。
	var wire recordWire
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrInvalidRecord, err)
	}

	parsed, err := manifest.Parse(wire.Manifest)
	if err != nil {
		return Record{}, fmt.Errorf("%w: manifest: %w", ErrInvalidRecord, err)
	}

	record := Record{
		FormatVersion: wire.FormatVersion,
		TransactionID: wire.TransactionID,
		Directory:     wire.Directory,
		Enabled:       wire.Enabled,
		Source:        wire.Source,
		Manifest:      parsed,
	}
	if err := validateFields(record); err != nil {
		return Record{}, err
	}

	return record, nil
}

// Encode 校验并编码一条安装记录。
//
// 只接受通过校验的记录；非法调用方输入返回错误，而不是被静默规范化。输出
// 使用 encoding/json/v2 的确定性字段顺序。
func Encode(record Record) ([]byte, error) {
	canonical, err := validateRecord(record)
	if err != nil {
		return nil, err
	}

	data, err := json.Marshal(canonical)
	if err != nil {
		return nil, fmt.Errorf("%w: encode: %w", ErrInvalidRecord, err)
	}

	return data, nil
}

// VersionDirectory 返回记录使用的规范版本目录。
//
// 目录固定为 "<id>/versions/<version>-<transactionID>"，使用 "/" 分隔的
// 逻辑相对路径，不经过平台路径拼接。id 与 version 必须是单个规范路径段，
// transactionID 必须是 26 位大写 Base32 文本。
func VersionDirectory(id, version, transactionID string) (string, error) {
	if err := validateTransactionID(transactionID); err != nil {
		return "", err
	}
	if err := validateID(id); err != nil {
		return "", fmt.Errorf("%w: plugin id %q: %w", ErrInvalidDirectory, id, err)
	}
	if err := validateVersion(version); err != nil {
		return "", fmt.Errorf("%w: version %q: %w", ErrInvalidDirectory, version, err)
	}

	directory := id + "/versions/" + version + "-" + transactionID

	// 再用归档路径规则确认整条逻辑路径可安全映射，且没有被规范化改写。
	normalized, err := archive.NormalizePath(directory)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidDirectory, err)
	}
	if normalized != directory {
		return "", fmt.Errorf("%w: %q is not canonical", ErrInvalidDirectory, directory)
	}

	return directory, nil
}

// Catalog 是安装记录的并发安全内存快照。
//
// 读取不等待磁盘 I/O；Replace 先完整校验候选快照，再一次性切换。类型包含
// 互斥锁，不应复制。
type Catalog struct {
	mu      sync.RWMutex
	records map[string]Record
}

// New 返回一个空的内存目录。
func New() *Catalog {
	return &Catalog{records: make(map[string]Record)}
}

// Replace 用一份完整候选快照替换当前目录。
//
// 每条记录都会被重新校验并深复制；任何一条非法或出现重复插件 ID 时，整份
// 更新失败且保留旧快照。全部通过后才在写锁内一次性切换。
func (c *Catalog) Replace(records []Record) error {
	if c == nil {
		return errNilCatalog
	}

	next := make(map[string]Record, len(records))
	for _, record := range records {
		canonical, err := validateRecord(record)
		if err != nil {
			return err
		}
		id := canonical.Manifest.ID
		if _, exists := next[id]; exists {
			return fmt.Errorf("%w: %q", ErrDuplicateID, id)
		}
		next[id] = canonical
	}

	c.mu.Lock()
	c.records = next
	c.mu.Unlock()

	return nil
}

// Lookup 按插件 ID 返回记录的深复制。
func (c *Catalog) Lookup(id string) (Record, bool) {
	if c == nil {
		return Record{}, false
	}

	c.mu.RLock()
	record, ok := c.records[id]
	c.mu.RUnlock()
	if !ok {
		return Record{}, false
	}

	return record.Clone(), true
}

// Snapshot 返回按插件 ID 升序排列的深复制快照。
func (c *Catalog) Snapshot() []Record {
	if c == nil {
		return nil
	}

	c.mu.RLock()
	records := make([]Record, 0, len(c.records))
	for _, record := range c.records {
		records = append(records, record.Clone())
	}
	c.mu.RUnlock()

	slices.SortFunc(records, func(a, b Record) int {
		return strings.Compare(a.Manifest.ID, b.Manifest.ID)
	})

	return records
}

// recordWire 是记录 JSON 的结构化解码目标；清单保留原始字节以便复用
// manifest.Parse。
type recordWire struct {
	FormatVersion uint32         `json:"formatVersion"`
	TransactionID string         `json:"transactionId"`
	Directory     string         `json:"directory"`
	Enabled       bool           `json:"enabled"`
	Source        Source         `json:"source"`
	Manifest      jsontext.Value `json:"manifest"`
}

// validateRecord 重新验证内嵌清单并返回规范化、深复制的记录。
func validateRecord(record Record) (Record, error) {
	data, err := json.Marshal(record.Manifest)
	if err != nil {
		return Record{}, fmt.Errorf("%w: encode manifest: %w", ErrInvalidRecord, err)
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return Record{}, fmt.Errorf("%w: manifest: %w", ErrInvalidRecord, err)
	}
	record.Manifest = parsed
	if err := validateFields(record); err != nil {
		return Record{}, err
	}

	return record, nil
}

// validateFields 检查记录级语义和目录身份，不重复验证清单内部结构。
func validateFields(record Record) error {
	if record.FormatVersion != RecordFormatVersion {
		return fmt.Errorf("%w: got %d, want %d",
			ErrUnsupportedFormatVersion, record.FormatVersion, RecordFormatVersion)
	}
	if err := validateTransactionID(record.TransactionID); err != nil {
		return err
	}
	if err := ValidateSource(record.Source); err != nil {
		return err
	}

	expected, err := VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return err
	}
	if record.Directory != expected {
		return fmt.Errorf("%w: got %q, want %q", ErrInvalidDirectory, record.Directory, expected)
	}

	return nil
}

// ValidateSource 校验安装记录使用的来源类型与名称。
//
// 这是安装器接收市场来源前的边界检查；远程来源只接受仓库标识，不接受
// URL、查询参数或本地路径，避免把敏感路径或未经约束的地址写入持久化记录。
func ValidateSource(source Source) error {
	switch source.Kind {
	case SourceLocal:
		if err := validateSourceName(source.Name); err != nil {
			return err
		}
	case SourceOfficial, SourceThirdParty:
		if !sourceRepositoryRegexp.MatchString(source.Name) {
			return fmt.Errorf("%w: %q", ErrInvalidSourceName, source.Name)
		}
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedSource, source.Kind)
	}

	return nil
}

// validateTransactionID 检查 26 位大写 RFC 4648 Base32 文本。
func validateTransactionID(id string) error {
	if len(id) != transactionIDLength {
		return fmt.Errorf("%w: %q must be %d characters", ErrInvalidTransactionID, id, transactionIDLength)
	}
	for i := 0; i < len(id); i++ {
		if !strings.ContainsRune(base32TransactionSet, rune(id[i])) {
			return fmt.Errorf("%w: %q contains invalid character", ErrInvalidTransactionID, id)
		}
	}

	return nil
}

// validateID 检查插件 ID 是单个规范路径段且符合 manifest 的 ID 形态。
func validateID(id string) error {
	if len(id) < minIDLength || len(id) > maxIDLength || !idRegexp.MatchString(id) {
		return fmt.Errorf("%w: %q must be lowercase dot-separated organization form", ErrInvalidDirectory, id)
	}
	if strings.Contains(id, "/") {
		return fmt.Errorf("%w: %q must be a single path segment", ErrInvalidDirectory, id)
	}

	return validateCanonicalSegment(id)
}

// validateVersion 检查版本是单个规范路径段和严格三段语义化版本。
func validateVersion(version string) error {
	if len(version) == 0 || len(version) > maxVersionLength || !isStrictSemver(version) {
		return fmt.Errorf("%w: %q must be MAJOR.MINOR.PATCH without leading v", ErrInvalidDirectory, version)
	}
	if strings.Contains(version, "/") {
		return fmt.Errorf("%w: %q must be a single path segment", ErrInvalidDirectory, version)
	}

	return validateCanonicalSegment(version)
}

// validateCanonicalSegment 确认值经过归档路径规则后保持不变。
func validateCanonicalSegment(value string) error {
	normalized, err := archive.NormalizePath(value)
	if err != nil {
		return err
	}
	if normalized != value {
		return fmt.Errorf("%q is not a canonical path segment", value)
	}

	return nil
}

// validateSourceName 检查来源名称是单个本地包文件名。
//
// 拒绝绝对路径、盘符、反斜杠、分隔符、"."/".."、Windows 保留设备名和
// 非法字符；不要求扩展名，扩展名由安装入口自行判断。
func validateSourceName(name string) error {
	if name == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalidSourceName)
	}
	// 与 schema 的 MaxLength 一致，保证 Encode 的输出仍能被 Parse 接受。
	if utf8.RuneCountInString(name) > maxSourceNameLength {
		return fmt.Errorf("%w: name exceeds %d characters", ErrInvalidSourceName, maxSourceNameLength)
	}
	if strings.Contains(name, "/") {
		return fmt.Errorf("%w: %q must be a single file name", ErrInvalidSourceName, name)
	}
	if err := validateCanonicalSegment(name); err != nil {
		return fmt.Errorf("%w: %q: %w", ErrInvalidSourceName, name, err)
	}

	return nil
}

// isStrictSemver 判断版本是否是不带 v 的三段语义化版本。
//
// 与 manifest 的版本规则保持一致：先确认核心部分恰为三段数字，再交给
// x/mod/semver 校验预发布和构建元数据。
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
