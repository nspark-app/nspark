package runtime

import "testing"

// TestSandboxStorageFollowsManifest 验证只有清单声明 plugin.storage 时才开放
// 持久化分区；未声明时保持 Storage 模块拒绝。
func TestSandboxStorageFollowsManifest(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "声明存储能力", enabled: true},
		{name: "未声明存储能力", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Session{
				identity:       Identity{PluginID: "dev.example.demo"},
				storageEnabled: tc.enabled,
			}
			sandbox := s.sandbox()
			if sandbox.Storage != "dev.example.demo" {
				t.Fatalf("Storage 分区 = %q", sandbox.Storage)
			}
			if sandbox.Limits == nil || sandbox.Limits.Storage != 0 {
				t.Fatalf("Storage 分区配额 = %v，期望 0", sandbox.Limits)
			}
			if sandbox.DisableStorage == tc.enabled {
				t.Fatalf("DisableStorage = %v，期望 %v", sandbox.DisableStorage, !tc.enabled)
			}
		})
	}
}
