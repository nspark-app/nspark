// Package market 提供 NSpark 插件市场的官方目录快照、缓存与 Release 资产下载。
//
// 本包是内部基础切片：只处理目录 JSON 的严格解析、带抓取时间的本地缓存和
// 受限资产下载；不执行插件、不解压或安装包，也不授予能力。安装前仍由
// install 包完成全部 `.nspp` 格式、兼容性和安全解包检查。
package market

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/mod/semver"
)

const (
	// CatalogFormatVersion 是当前支持的官方目录格式版本。
	CatalogFormatVersion uint32 = 1
	// SourceOfficial 表示条目来自官方目录仓库。
	SourceOfficial = "official"
	// SourceThirdParty 表示条目来自 GitHub topic 第三方发现。
	SourceThirdParty = "third-party"
	// officialRepository 同时维护官方目录和其插件包的 Release 资产。
	officialRepository = "nspark-app/plugins"
	// DefaultCatalogURL 是官方插件目录的发布地址。
	DefaultCatalogURL = "https://raw.githubusercontent.com/" + officialRepository + "/master/catalog.json"
)

// 目录字段的首发边界。
//
// 这些数值是本模块的保守输入上限，用于拒绝明显异常的元数据；它们不是
// 插件包体积或用户数据的最终产品限制。
const (
	defaultMaxCatalogBytes int64 = 2 << 20  // 2 MiB
	defaultMaxAssetBytes   int64 = 64 << 20 // 64 MiB
	maxNameLength                = 128
	maxDescriptionLength         = 2048
	maxCategoryLength            = 32
	maxRepositoryLength          = 140
	maxTagLength                 = 128
	maxAssetNameLength           = 255
	maxPlatformLength            = 32
	maxPermissionLength          = 64
	maxPlatforms                 = 16
	maxPermissions               = 64
)

// idPattern 与插件清单的 ID 形态保持一致：小写、点分的组织/反向域名形式。
const idPattern = `^[a-z]([a-z0-9_-]*[a-z0-9_])?(\.[a-z]([a-z0-9_-]*[a-z0-9_])?)+$`

var (
	idRegexp         = regexp.MustCompile(idPattern)
	repositoryRegexp = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	tagRegexp        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)
	platformRegexp   = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

	// ErrInvalidCatalog 表示目录 JSON 语法、结构或字段边界不合法。
	ErrInvalidCatalog = errors.New("market: invalid catalog")
	// ErrFetch 表示目录网络请求失败或返回非成功状态。
	ErrFetch = errors.New("market: catalog fetch failed")
	// ErrInvalidCache 表示本地缓存内容无法解析或与目录身份不一致。
	ErrInvalidCache = errors.New("market: invalid cache")
	// ErrDownload 表示 Release 资产下载失败或超出本地限制。
	ErrDownload = errors.New("market: asset download failed")
)

// Release 描述目录条目对应的 GitHub Release 资产规则。
//
// Tag 是 Release 标签，Asset 是同一 Release 中的资产文件名；两者都由目录
// 维护者提供，客户端不根据插件包自述推断。
type Release struct {
	Tag   string `json:"tag"`
	Asset string `json:"asset"`
}

// Entry 是官方目录中的一个插件条目。
//
// 条目只描述发现和下载所需的元数据，不代表插件包已通过格式或安全检查；
// Version 必须与 Release 资产内的清单版本一致，由安装预览再次核对。
type Entry struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Category    string   `json:"category,omitempty"`
	IconURL     string   `json:"iconUrl,omitempty"`
	Repository  string   `json:"repository"`
	Release     Release  `json:"release"`
	Version     string   `json:"version"`
	Platforms   []string `json:"platforms,omitempty"`
	Permissions []string `json:"permissions,omitempty"`
	UpdatedAt   string   `json:"updatedAt"`
	Source      string   `json:"-"`
}

// SupportsPlatform 沿用目录的兼容约定，未声明平台时不限制安装。
func (entry Entry) SupportsPlatform(platform string) bool {
	return len(entry.Platforms) == 0 || slices.Contains(entry.Platforms, platform)
}

// Clone 返回条目的深复制。
func (entry Entry) Clone() Entry {
	entry.Platforms = append([]string(nil), entry.Platforms...)
	entry.Permissions = append([]string(nil), entry.Permissions...)

	return entry
}

// Catalog 是一份通过校验的官方目录内容。
type Catalog struct {
	FormatVersion uint32  `json:"formatVersion"`
	Plugins       []Entry `json:"plugins"`
}

// Snapshot 是目录内容与抓取信息的组合。
//
// Source 固定为官方目录；FetchedAt 是本地抓取或缓存保存时间，UI 用来展示
// “缓存时间”并提示可能过期。
type Snapshot struct {
	Catalog
	Source    string
	FetchedAt string
}

// MergeSnapshots 合并官方目录与第三方发现结果，并按插件 ID 去重；官方目录优先。
func MergeSnapshots(official, thirdParty Snapshot) Snapshot {
	entries := make([]Entry, 0, len(official.Plugins)+len(thirdParty.Plugins))
	seen := make(map[string]struct{}, len(official.Plugins)+len(thirdParty.Plugins))
	for _, entry := range official.Plugins {
		entries = append(entries, entry.Clone())
		seen[entry.ID] = struct{}{}
	}
	for _, entry := range thirdParty.Plugins {
		if _, ok := seen[entry.ID]; ok {
			continue
		}
		entries = append(entries, entry.Clone())
		seen[entry.ID] = struct{}{}
	}
	result := official.Clone()
	result.Plugins = entries
	return result
}

// Clone 返回快照的深复制。
func (snapshot Snapshot) Clone() Snapshot {
	entries := make([]Entry, len(snapshot.Plugins))
	for index, entry := range snapshot.Plugins {
		entries[index] = entry.Clone()
	}
	snapshot.Plugins = entries

	return snapshot
}

// EntryByID 按插件 ID 查找条目。
func (snapshot Snapshot) EntryByID(id string) (Entry, bool) {
	for _, entry := range snapshot.Plugins {
		if entry.ID == id {
			return entry.Clone(), true
		}
	}

	return Entry{}, false
}

// validateEntry 校验单个目录条目的字段边界与身份形态。
func validateEntry(entry Entry) error {
	if !idRegexp.MatchString(entry.ID) {
		return fmt.Errorf("%w: plugin id %q", ErrInvalidCatalog, entry.ID)
	}
	if name := strings.TrimSpace(entry.Name); name == "" || utf8.RuneCountInString(entry.Name) > maxNameLength {
		return fmt.Errorf("%w: %s name", ErrInvalidCatalog, entry.ID)
	}
	if utf8.RuneCountInString(entry.Description) > maxDescriptionLength {
		return fmt.Errorf("%w: %s description exceeds %d characters", ErrInvalidCatalog, entry.ID, maxDescriptionLength)
	}
	if utf8.RuneCountInString(entry.Category) > maxCategoryLength {
		return fmt.Errorf("%w: %s category exceeds %d characters", ErrInvalidCatalog, entry.ID, maxCategoryLength)
	}
	if entry.IconURL != "" {
		parsed, err := url.Parse(entry.IconURL)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return fmt.Errorf("%w: %s icon url must be an absolute https url", ErrInvalidCatalog, entry.ID)
		}
	}
	if len(entry.Repository) > maxRepositoryLength || !repositoryRegexp.MatchString(entry.Repository) {
		return fmt.Errorf("%w: %s repository %q", ErrInvalidCatalog, entry.ID, entry.Repository)
	}
	if entry.Source == SourceOfficial && !strings.EqualFold(entry.Repository, officialRepository) {
		return fmt.Errorf("%w: %s official release repository must be %s", ErrInvalidCatalog, entry.ID, officialRepository)
	}
	if !isStrictVersion(entry.Version) {
		return fmt.Errorf("%w: %s version %q", ErrInvalidCatalog, entry.ID, entry.Version)
	}
	if len(entry.Release.Tag) > maxTagLength || !tagRegexp.MatchString(entry.Release.Tag) {
		return fmt.Errorf("%w: %s release tag %q", ErrInvalidCatalog, entry.ID, entry.Release.Tag)
	}
	if err := validateAssetName(entry.Release.Asset); err != nil {
		return fmt.Errorf("%w: %s %w", ErrInvalidCatalog, entry.ID, err)
	}
	if _, err := parseTimestamp(entry.UpdatedAt); err != nil {
		return fmt.Errorf("%w: %s updatedAt %q: %w", ErrInvalidCatalog, entry.ID, entry.UpdatedAt, err)
	}
	if len(entry.Platforms) > maxPlatforms {
		return fmt.Errorf("%w: %s platforms exceed %d", ErrInvalidCatalog, entry.ID, maxPlatforms)
	}
	for _, platform := range entry.Platforms {
		if !platformRegexp.MatchString(platform) {
			return fmt.Errorf("%w: %s platform %q", ErrInvalidCatalog, entry.ID, platform)
		}
	}
	if len(entry.Permissions) > maxPermissions {
		return fmt.Errorf("%w: %s permissions exceed %d", ErrInvalidCatalog, entry.ID, maxPermissions)
	}
	for _, permission := range entry.Permissions {
		if permission == "" || len(permission) > maxPermissionLength {
			return fmt.Errorf("%w: %s permission %q", ErrInvalidCatalog, entry.ID, permission)
		}
	}

	return nil
}

// isStrictVersion 判断版本是否是不带 v 的严格三段语义化版本。
//
// x/mod/semver 接受 v1、v1.2 等简写；目录版本必须与清单一致，因此先确认
// 核心部分恰为三段数字，再交给 semver 校验预发布和构建元数据语法。
func isStrictVersion(version string) bool {
	if version == "" || version[0] == 'v' || version[0] == 'V' {
		return false
	}
	core := version
	if index := strings.IndexAny(core, "-+"); index >= 0 {
		core = core[:index]
	}
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		for index := 0; index < len(part); index++ {
			if part[index] < '0' || part[index] > '9' {
				return false
			}
		}
	}

	return semver.IsValid("v" + version)
}

// validateAssetName 检查 Release 资产是单个安全的 `.nspp` 文件名。
func validateAssetName(name string) error {
	if name == "" || len(name) > maxAssetNameLength {
		return fmt.Errorf("release asset %q", name)
	}
	if strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return fmt.Errorf("release asset %q is not a single file name", name)
	}
	for _, char := range name {
		if char < 0x20 || char == 0x7f {
			return fmt.Errorf("release asset %q contains control characters", name)
		}
	}
	if !strings.HasSuffix(name, ".nspp") {
		return fmt.Errorf("release asset %q must end in .nspp", name)
	}

	return nil
}
