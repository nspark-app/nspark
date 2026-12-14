package market

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// validCatalogJSON 是一份字段完整、可解析的官方目录样例。
const validCatalogJSON = `{
	"formatVersion": 1,
	"plugins": [{
		"id": "dev.nspark.example",
		"name": "示例插件",
		"description": "用于市场目录测试",
		"iconUrl": "https://example.com/icon.png",
		"repository": "nspark-app/plugins",
		"release": {"tag": "v1.2.3", "asset": "example-1.2.3.nspp"},
		"version": "1.2.3",
		"platforms": ["windows"],
		"permissions": ["clipboard.read"],
		"updatedAt": "2026-12-09T00:00:00Z"
	}]
}`

// mutateCatalog 在有效样例上替换一段文本，构造非法输入。
func mutateCatalog(t *testing.T, old, replacement string) []byte {
	t.Helper()
	if !strings.Contains(validCatalogJSON, old) {
		t.Fatalf("fixture does not contain %q", old)
	}

	return []byte(strings.Replace(validCatalogJSON, old, replacement, 1))
}

func TestParseCatalog(t *testing.T) {
	catalog, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatalf("ParseCatalog() error = %v", err)
	}
	if catalog.FormatVersion != CatalogFormatVersion || len(catalog.Plugins) != 1 {
		t.Fatalf("ParseCatalog() = %+v", catalog)
	}
	entry := catalog.Plugins[0]
	if entry.ID != "dev.nspark.example" || entry.Version != "1.2.3" ||
		entry.Release.Tag != "v1.2.3" || entry.Release.Asset != "example-1.2.3.nspp" {
		t.Fatalf("entry = %+v", entry)
	}

	// 修改解析结果不得影响再次读取的目录。
	catalog.Plugins[0].Platforms[0] = "linux"
	again, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatalf("ParseCatalog() second error = %v", err)
	}
	if again.Plugins[0].Platforms[0] != "windows" {
		t.Fatal("ParseCatalog() 返回了共享切片")
	}
}

func TestParseCatalogReleaseBuildMetadata(t *testing.T) {
	const version = "1.2.3+Windows.7"
	data := strings.ReplaceAll(validCatalogJSON, "1.2.3", version)
	catalog, err := ParseCatalog([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	entry := catalog.Plugins[0]
	if entry.Version != version || entry.Release.Tag != "v"+version || entry.Release.Asset != "example-"+version+".nspp" {
		t.Fatalf("目录未保留发布标识: %+v", entry)
	}
}

func TestParseCatalogAllowsEmpty(t *testing.T) {
	catalog, err := ParseCatalog([]byte(`{"formatVersion": 1, "plugins": []}`))
	if err != nil {
		t.Fatalf("ParseCatalog(empty) error = %v", err)
	}
	if len(catalog.Plugins) != 0 {
		t.Fatalf("ParseCatalog(empty) = %+v", catalog)
	}
}

func TestParseCatalogRejectsInvalid(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{name: "缺少格式版本", data: []byte(`{"plugins": []}`)},
		{name: "未知格式版本", data: mutateCatalog(t, `"formatVersion": 1`, `"formatVersion": 2`)},
		{name: "顶层未知字段", data: mutateCatalog(t, `"plugins"`, `"extra": true, "plugins"`)},
		{name: "条目未知字段", data: mutateCatalog(t, `"version": "1.2.3"`, `"version": "1.2.3", "unknown": 1`)},
		{name: "条目自报来源", data: mutateCatalog(t, `"version": "1.2.3"`, `"version": "1.2.3", "source": "official"`)},
		{name: "重复插件 ID", data: []byte(`{"formatVersion":1,"plugins":[` +
			`{"id":"dev.nspark.example","name":"A","repository":"nspark-app/plugins","release":{"tag":"v1.0.0","asset":"a.nspp"},"version":"1.0.0","updatedAt":"2026-12-09T00:00:00Z"},` +
			`{"id":"dev.nspark.example","name":"B","repository":"nspark-app/plugins","release":{"tag":"v1.0.0","asset":"b.nspp"},"version":"1.0.0","updatedAt":"2026-12-09T00:00:00Z"}]}`)},
		{name: "插件 ID 大写", data: mutateCatalog(t, `"dev.nspark.example"`, `"Dev.nspark.example"`)},
		{name: "插件 ID 少于两段", data: mutateCatalog(t, `"dev.nspark.example"`, `"example"`)},
		{name: "插件 ID 超长", data: mutateCatalog(t, "dev.nspark.example", "dev."+strings.Repeat("a", 125))},
		{name: "插件 ID 为 Windows 保留名", data: mutateCatalog(t, "dev.nspark.example", "con.example")},
		{name: "名称为空", data: mutateCatalog(t, `"name": "示例插件"`, `"name": " "`)},
		{name: "分类过长", data: mutateCatalog(t, `"description": "用于市场目录测试",`, `"description": "用于市场目录测试", "category": "`+strings.Repeat("长", maxCategoryLength+1)+`",`)},
		{name: "版本非语义化", data: mutateCatalog(t, `"version": "1.2.3"`, `"version": "1.2"`)},
		{name: "仓库缺少所有者", data: mutateCatalog(t, `"nspark-app/plugins"`, `"plugins"`)},
		{name: "仓库带额外路径", data: mutateCatalog(t, `"nspark-app/plugins"`, `"nspark-app/plugins/extra"`)},
		{name: "非官方发布仓库", data: mutateCatalog(t, `"nspark-app/plugins"`, `"community/plugins"`)},
		{name: "标签带斜杠", data: mutateCatalog(t, `"tag": "v1.2.3"`, `"tag": "release/v1.2.3"`)},
		{name: "资产带路径", data: mutateCatalog(t, `"asset": "example-1.2.3.nspp"`, `"asset": "dist/example.nspp"`)},
		{name: "资产穿越", data: mutateCatalog(t, `"asset": "example-1.2.3.nspp"`, `"asset": "../example.nspp"`)},
		{name: "资产非 nspark", data: mutateCatalog(t, `"asset": "example-1.2.3.nspp"`, `"asset": "example.zip"`)},
		{name: "图标非 https", data: mutateCatalog(t, `"https://example.com/icon.png"`, `"http://example.com/icon.png"`)},
		{name: "平台非法", data: mutateCatalog(t, `"windows"`, `"Windows"`)},
		{name: "权限为空", data: mutateCatalog(t, `"clipboard.read"`, `""`)},
		{name: "更新时间非法", data: mutateCatalog(t, `"2026-12-09T00:00:00Z"`, `"2026-12-09"`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseCatalog(tc.data); !errors.Is(err, ErrInvalidCatalog) {
				t.Fatalf("ParseCatalog() error = %v, want ErrInvalidCatalog", err)
			}
		})
	}
}

func TestSnapshotCloneAndLookup(t *testing.T) {
	catalog, err := ParseCatalog([]byte(validCatalogJSON))
	if err != nil {
		t.Fatal(err)
	}
	snapshot := Snapshot{Catalog: catalog, Source: SourceOfficial, FetchedAt: "2026-12-09T00:00:00Z"}
	clone := snapshot.Clone()
	clone.Plugins[0].Permissions[0] = "changed"
	if snapshot.Plugins[0].Permissions[0] != "clipboard.read" {
		t.Fatal("Snapshot.Clone() 返回了共享切片")
	}
	entry, ok := snapshot.EntryByID("dev.nspark.example")
	if !ok || entry.Name != "示例插件" {
		t.Fatalf("EntryByID() = %+v, %v", entry, ok)
	}
	entry.Permissions[0] = "changed"
	if snapshot.Plugins[0].Permissions[0] != "clipboard.read" {
		t.Fatal("EntryByID() 返回了共享切片")
	}
	if _, ok := snapshot.EntryByID("dev.nspp.missing"); ok {
		t.Fatal("EntryByID() 找到了不存在的 ID")
	}
	if !reflect.DeepEqual(snapshot.Catalog, catalog) {
		t.Fatal("Snapshot 与输入目录不一致")
	}
}
