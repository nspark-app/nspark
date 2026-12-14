package market

import (
	"encoding/json/v2"
	"fmt"
	"time"
)

// catalogWire 是官方目录 JSON 的顶层结构。
type catalogWire struct {
	FormatVersion uint32  `json:"formatVersion"`
	Plugins       []Entry `json:"plugins"`
}

// ParseCatalog 严格解析并校验一份官方目录 JSON。
//
// JSON 使用 encoding/json/v2 的严格语义：拒绝重复成员、未知成员、大小写不
// 精确的字段名和非法 UTF-8。随后检查格式版本、插件 ID 唯一性及每个条目的
// 字段边界；任何一处失败都会拒绝整份目录，不返回部分结果。
func ParseCatalog(data []byte) (Catalog, error) {
	return parseCatalog(data, SourceOfficial)
}

// 条目来源由目录请求或缓存外层指定，不能由插件元数据自行声明。
func parseCatalog(data []byte, source string) (Catalog, error) {
	if err := catalogResponse(data); err != nil {
		return Catalog{}, fmt.Errorf("%w: %w", ErrInvalidCatalog, err)
	}
	var wire catalogWire
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return Catalog{}, fmt.Errorf("%w: %w", ErrInvalidCatalog, err)
	}
	catalog := Catalog{
		FormatVersion: wire.FormatVersion,
		Plugins:       make([]Entry, len(wire.Plugins)),
	}
	for index, entry := range wire.Plugins {
		entry.Source = source
		catalog.Plugins[index] = entry.Clone()
	}
	if err := validateCatalog(catalog); err != nil {
		return Catalog{}, err
	}

	return catalog, nil
}

// validateCatalog 校验整份目录；网络解析与缓存保存共用同一套规则。
func validateCatalog(catalog Catalog) error {
	if catalog.FormatVersion != CatalogFormatVersion {
		return fmt.Errorf("%w: format version %d is not supported", ErrInvalidCatalog, catalog.FormatVersion)
	}
	seen := make(map[string]struct{}, len(catalog.Plugins))
	for _, entry := range catalog.Plugins {
		if err := validateEntry(entry); err != nil {
			return err
		}
		if _, exists := seen[entry.ID]; exists {
			return fmt.Errorf("%w: duplicate plugin id %q", ErrInvalidCatalog, entry.ID)
		}
		seen[entry.ID] = struct{}{}
	}

	return nil
}

// parseTimestamp 只接受 RFC3339 时间文本。
func parseTimestamp(value string) (time.Time, error) {
	return time.Parse(time.RFC3339, value)
}
