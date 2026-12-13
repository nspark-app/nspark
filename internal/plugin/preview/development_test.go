package preview

import (
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

func TestDevelopmentEntryAndReload(test *testing.T) {
	plugin := manifest.Manifest{
		ID: "dev.example.tool",
		Entries: []manifest.Entry{{
			Code: "quick", Params: map[string]string{"mode": "compact"},
		}},
	}
	entry, err := developmentEntry(plugin, "quick")
	if err != nil || entry.Params["mode"] != "compact" {
		test.Fatalf("选择清单入口失败，入口 %+v，错误 %v", entry, err)
	}
	if _, err := developmentEntry(plugin, "missing"); err == nil {
		test.Fatal("接受不存在的入口")
	}
	plugin.Entries = append(plugin.Entries,
		manifest.Entry{Code: "background", Mode: manifest.EntryModeNone},
		manifest.Entry{Code: "dynamic", MainPush: true},
		manifest.Entry{Code: "content", Type: "over"},
	)
	plugin.DataMigrationEntry = "background"
	for _, code := range []string{"background", "dynamic", "content"} {
		if _, err := developmentEntry(plugin, code); err == nil {
			test.Fatalf("开发窗口执行了不支持的入口：%s", code)
		}
	}
	for _, scenario := range []struct {
		updated manifest.Manifest
		wantErr bool
	}{
		{updated: manifest.Manifest{ID: plugin.ID, Entries: []manifest.Entry{{Code: "quick", Params: map[string]string{"mode": "compact"}}}}},
		{updated: manifest.Manifest{ID: plugin.ID, Entries: []manifest.Entry{{Code: "quick", Params: map[string]string{"mode": "expanded"}}}}, wantErr: true},
		{updated: manifest.Manifest{ID: "dev.example.other", Entries: plugin.Entries}, wantErr: true},
		{updated: manifest.Manifest{ID: plugin.ID, Entries: []manifest.Entry{{Code: "quick", Mode: manifest.EntryModeNone}}}, wantErr: true},
	} {
		err := checkReload(plugin.ID, entry, scenario.updated)
		if (err != nil) != scenario.wantErr {
			test.Fatal("允许运行期间更改入口身份或参数")
		}
	}
	if err := checkReload(plugin.ID, entry, plugin); err != nil {
		test.Fatalf("允许仅更新插件其他元数据，错误 %v", err)
	}
}
