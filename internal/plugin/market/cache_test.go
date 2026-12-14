package market

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// testSnapshot 返回一份带抓取时间的有效快照。
func testSnapshot(t *testing.T) Snapshot {
	t.Helper()
	catalog, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatal(err)
	}

	return Snapshot{Catalog: catalog, Source: SourceOfficial, FetchedAt: "2026-12-09T12:00:00Z"}
}

func TestCacheRoundTrip(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "nested", "catalog.json")}
	snapshot := testSnapshot(t)
	if err := cache.Save(snapshot); err != nil {
		t.Fatalf("Save() error = %v", err)
	}
	loaded, err := cache.Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.Source != snapshot.Source || loaded.FetchedAt != snapshot.FetchedAt ||
		len(loaded.Plugins) != 1 || loaded.Plugins[0].ID != snapshot.Plugins[0].ID ||
		loaded.Plugins[0].Release.Asset != snapshot.Plugins[0].Release.Asset || loaded.Plugins[0].Source != SourceOfficial {
		t.Fatalf("Load() = %+v, want %+v", loaded, snapshot)
	}
}

func TestCacheOverwritesAtomically(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	first := testSnapshot(t)
	first.FetchedAt = "2026-12-09T12:00:00Z"
	if err := cache.Save(first); err != nil {
		t.Fatal(err)
	}
	second := testSnapshot(t)
	second.FetchedAt = "2026-12-09T13:00:00Z"
	if err := cache.Save(second); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.FetchedAt != second.FetchedAt {
		t.Fatalf("FetchedAt = %q, want %q", loaded.FetchedAt, second.FetchedAt)
	}
	// 保存成功后不应残留临时文件。
	entries, err := os.ReadDir(filepath.Dir(cache.Path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != "catalog.json" {
			t.Fatalf("缓存目录残留文件 %q", entry.Name())
		}
	}
}

func TestThirdPartyCacheRestoresEntrySource(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "third-party.json")}
	snapshot := Snapshot{
		Catalog: Catalog{FormatVersion: CatalogFormatVersion, Plugins: []Entry{{
			ID: "dev.community.example", Name: "Community", Repository: "community/example",
			Release: Release{Tag: "v1.0.0", Asset: "community.nspp"},
			Version: "1.0.0", UpdatedAt: "2026-12-10T00:00:00Z", Source: SourceThirdParty,
		}}},
		Source: SourceThirdParty, FetchedAt: "2026-12-10T00:00:00Z",
	}
	if err := cache.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	loaded, err := cache.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Plugins) != 1 || loaded.Plugins[0].Source != SourceThirdParty {
		t.Fatalf("third-party cache source = %+v", loaded.Plugins)
	}
}

func TestOfficialCacheRequiresOfficialReleaseRepository(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json"), ExpectedSource: SourceOfficial}
	snapshot := testSnapshot(t)
	snapshot.Plugins[0].Repository = "NSpark-App/Plugins"
	if err := cache.Save(snapshot); err != nil {
		t.Fatal(err)
	}
	snapshot.Plugins[0].Repository = "community/plugins"
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) || !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("Save() accepted an unofficial release repository: %v", err)
	}
	data, err := os.ReadFile(cache.Path)
	if err != nil {
		t.Fatal(err)
	}
	// 模拟旧版已写入的缓存；读取时也要用当前的官方仓库规则复核。
	old := bytes.Replace(data, []byte("NSpark-App/Plugins"), []byte("community/plugins"), 1)
	if err := os.WriteFile(cache.Path, old, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.Load(); !errors.Is(err, ErrInvalidCache) || !errors.Is(err, ErrInvalidCatalog) {
		t.Fatalf("Load() accepted an unofficial release repository: %v", err)
	}
}

func TestCacheMissing(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	if _, err := cache.Load(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Load() error = %v, want os.ErrNotExist", err)
	}
}

func TestCacheRejectsOtherCatalogSource(test *testing.T) {
	cache := Cache{Path: filepath.Join(test.TempDir(), "catalog.json"), ExpectedSource: SourceOfficial}
	snapshot := testSnapshot(test)
	if err := cache.Save(snapshot); err != nil {
		test.Fatal(err)
	}
	cache.ExpectedSource = SourceThirdParty
	if _, err := cache.Load(); !errors.Is(err, ErrInvalidCache) {
		test.Fatalf("Load() error = %v, want ErrInvalidCache", err)
	}
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) {
		test.Fatalf("Save() error = %v, want ErrInvalidCache", err)
	}
}

func TestCacheRejectsInvalidContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		data string
	}{
		{name: "损坏 JSON", data: `{`},
		{name: "未知字段", data: `{"formatVersion":1,"source":"official","fetchedAt":"2026-12-09T12:00:00Z","catalog":{"formatVersion":1,"plugins":[]},"extra":1}`},
		{name: "来源不符", data: `{"formatVersion":1,"source":"unknown-source","fetchedAt":"2026-12-09T12:00:00Z","catalog":{"formatVersion":1,"plugins":[]}}`},
		{name: "时间非法", data: `{"formatVersion":1,"source":"official","fetchedAt":"yesterday","catalog":{"formatVersion":1,"plugins":[]}}`},
		{name: "目录版本不符", data: `{"formatVersion":2,"source":"official","fetchedAt":"2026-12-09T12:00:00Z","catalog":{"formatVersion":1,"plugins":[]}}`},
		{name: "目录内容非法", data: `{"formatVersion":1,"source":"official","fetchedAt":"2026-12-09T12:00:00Z","catalog":{"formatVersion":1,"plugins":[{"id":"BAD"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
			if err := os.WriteFile(cache.Path, []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := cache.Load(); !errors.Is(err, ErrInvalidCache) {
				t.Fatalf("Load() error = %v, want ErrInvalidCache", err)
			}
		})
	}
}

// TestCacheRejectsOversizedContent 验证缓存不会接受合法 JSON 后追加的超限内容。
func TestCacheRejectsOversizedContent(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	if err := cache.Save(testSnapshot(t)); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(cache.Path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(bytes.Repeat([]byte("x"), int(maxCacheBytes)))
	closeErr := file.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
	if _, err := cache.Load(); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Load() error = %v, want ErrInvalidCache", err)
	}
}

// 写入上限必须和读取一致，避免下一次离线时丢失原有的有效目录。
func TestCacheOversizedSavePreservesReadableSnapshot(test *testing.T) {
	cache := Cache{Path: filepath.Join(test.TempDir(), "catalog.json")}
	original := testSnapshot(test)
	if err := cache.Save(original); err != nil {
		test.Fatal(err)
	}
	updated := original.Clone()
	updated.Plugins[0].IconURL = "https://example.com/" + strings.Repeat("a", int(maxCacheBytes))
	if err := cache.Save(updated); !errors.Is(err, ErrInvalidCache) {
		test.Errorf("超限写入返回 %v，期望 ErrInvalidCache", err)
	}
	loaded, err := cache.Load()
	if err != nil || len(loaded.Plugins) != 1 || loaded.Plugins[0].IconURL != original.Plugins[0].IconURL {
		test.Fatalf("原有缓存不可用：%v", err)
	}
}

func TestCacheSaveRejectsInvalidSnapshot(t *testing.T) {
	cache := Cache{Path: filepath.Join(t.TempDir(), "catalog.json")}
	snapshot := testSnapshot(t)
	snapshot.Source = "unknown-source"
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Save() error = %v, want ErrInvalidCache", err)
	}
	snapshot = testSnapshot(t)
	snapshot.Plugins[0].Source = SourceThirdParty
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Save(mixed sources) error = %v, want ErrInvalidCache", err)
	}
	snapshot = testSnapshot(t)
	snapshot.FetchedAt = "not-a-time"
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Save() error = %v, want ErrInvalidCache", err)
	}
	snapshot = testSnapshot(t)
	snapshot.Plugins = []Entry{{ID: "BAD"}}
	snapshot.FormatVersion = CatalogFormatVersion
	if err := cache.Save(snapshot); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Save(invalid catalog) error = %v, want ErrInvalidCache", err)
	}
	if err := (Cache{}).Save(testSnapshot(t)); !errors.Is(err, ErrInvalidCache) {
		t.Fatalf("Save(empty path) error = %v, want ErrInvalidCache", err)
	}
}
