package app

import (
	"strings"
	"testing"
)

// TestPluginAppUserModelID 验证前缀、长度上限与超长 ID 的稳定哈希后缀。
func TestPluginAppUserModelID(t *testing.T) {
	normal := pluginAppUserModelID("dev.example.demo")
	if normal != "nspark.plugin.dev.example.demo" {
		t.Fatalf("普通 AUMID = %q", normal)
	}

	long := strings.Repeat("a", 128)
	got := pluginAppUserModelID(long)
	if len(got) > pluginAUMIDMax {
		t.Fatalf("超长 AUMID 长度 = %d，期望不超过 %d", len(got), pluginAUMIDMax)
	}
	if !strings.HasPrefix(got, pluginAUMIDPrefix) || !strings.Contains(got, ".") {
		t.Fatalf("超长 AUMID 格式 = %q", got)
	}
	if again := pluginAppUserModelID(long); again != got {
		t.Fatalf("同一插件生成了不同 AUMID：%q vs %q", got, again)
	}
	other := pluginAppUserModelID(strings.Repeat("b", 128))
	if other == got {
		t.Fatal("不同超长插件 ID 生成了相同 AUMID")
	}
}
