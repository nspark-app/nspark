package market

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// cacheWire 是本地缓存文件的顶层结构。
//
// Catalog 保存完整目录原文，缓存时间与来源单独记录；读取缓存后仍走同一份
// ParseCatalog 校验，避免缓存成为绕过目录规则的入口。
type cacheWire struct {
	FormatVersion uint32         `json:"formatVersion"`
	Source        string         `json:"source"`
	FetchedAt     string         `json:"fetchedAt"`
	Catalog       jsontext.Value `json:"catalog"`
}

// Cache 是官方目录或第三方发现快照的本地文件缓存。
//
// Path 是缓存文件的绝对或相对路径，由调用方按应用缓存目录提供；本类型不
// 创建根目录以外的内容，也不缓存 Release 资产或安装包。
type Cache struct {
	Path string
}

// Save 原子写入一份目录快照。
//
// 先写同目录临时文件并同步，再替换目标文件；失败时保留上一份可读缓存。
func (cache Cache) Save(snapshot Snapshot) error {
	if cache.Path == "" {
		return fmt.Errorf("%w: cache path is empty", ErrInvalidCache)
	}
	if snapshot.Source != SourceOfficial && snapshot.Source != SourceThirdParty {
		return fmt.Errorf("%w: source %q", ErrInvalidCache, snapshot.Source)
	}
	if _, err := parseTimestamp(snapshot.FetchedAt); err != nil {
		return fmt.Errorf("%w: fetchedAt %q: %w", ErrInvalidCache, snapshot.FetchedAt, err)
	}
	if err := validateCatalog(snapshot.Catalog); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCache, err)
	}
	catalog, err := json.Marshal(snapshot.Catalog)
	if err != nil {
		return fmt.Errorf("%w: encode catalog: %w", ErrInvalidCache, err)
	}
	data, err := json.Marshal(cacheWire{
		FormatVersion: CatalogFormatVersion,
		Source:        snapshot.Source,
		FetchedAt:     snapshot.FetchedAt,
		Catalog:       jsontext.Value(catalog),
	})
	if err != nil {
		return fmt.Errorf("%w: encode: %w", ErrInvalidCache, err)
	}

	dir := filepath.Dir(cache.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("%w: create cache dir: %w", ErrInvalidCache, err)
	}
	temp, err := os.CreateTemp(dir, ".catalog-*.tmp")
	if err != nil {
		return fmt.Errorf("%w: create temporary cache: %w", ErrInvalidCache, err)
	}
	tempName := temp.Name()
	removeTemp := true
	defer func() {
		if removeTemp {
			os.Remove(tempName)
		}
	}()
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return fmt.Errorf("%w: write cache: %w", ErrInvalidCache, err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("%w: sync cache: %w", ErrInvalidCache, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("%w: close cache: %w", ErrInvalidCache, err)
	}
	if err := os.Rename(tempName, cache.Path); err != nil {
		return fmt.Errorf("%w: replace cache: %w", ErrInvalidCache, err)
	}
	removeTemp = false

	return nil
}

// Load 读取并校验缓存；文件不存在时返回包装 os.ErrNotExist 的错误。
func (cache Cache) Load() (Snapshot, error) {
	if cache.Path == "" {
		return Snapshot{}, fmt.Errorf("%w: cache path is empty", ErrInvalidCache)
	}
	file, err := os.Open(cache.Path)
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()

	// 缓存文件只比目录原文多一层固定元数据，限制读取量避免异常文件耗尽内存。
	data, err := io.ReadAll(io.LimitReader(file, defaultMaxCatalogBytes+64<<10))
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: read: %w", ErrInvalidCache, err)
	}
	var wire cacheWire
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrInvalidCache, err)
	}
	if wire.FormatVersion != CatalogFormatVersion {
		return Snapshot{}, fmt.Errorf("%w: format version %d", ErrInvalidCache, wire.FormatVersion)
	}
	if wire.Source != SourceOfficial && wire.Source != SourceThirdParty {
		return Snapshot{}, fmt.Errorf("%w: source %q", ErrInvalidCache, wire.Source)
	}
	if _, err := parseTimestamp(wire.FetchedAt); err != nil {
		return Snapshot{}, fmt.Errorf("%w: fetchedAt %q: %w", ErrInvalidCache, wire.FetchedAt, err)
	}
	catalog, err := ParseCatalog(wire.Catalog)
	if err != nil {
		return Snapshot{}, fmt.Errorf("%w: %w", ErrInvalidCache, err)
	}

	if wire.Source == SourceThirdParty {
		for index := range catalog.Plugins {
			catalog.Plugins[index].Source = SourceThirdParty
		}
	}
	return Snapshot{Catalog: catalog, Source: wire.Source, FetchedAt: wire.FetchedAt}, nil
}
