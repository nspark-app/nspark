package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInspectResourcesListsGeneratedAndExplicit 验证资源清单包含生成成员与显式资源，
// 且不执行编译器。
func TestInspectResourcesListsGeneratedAndExplicit(t *testing.T) {
	projectDir, _ := createTestProject(t)
	dir := projectDir
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	m, infos, err := InspectResources(context.Background(), dir, PackOptions{
		Source: DefaultSource, Resources: []string{"assets"}, Policy: testPolicy(),
	})
	if err != nil {
		t.Fatalf("InspectResources() error = %v", err)
	}
	if m.ID == "" {
		t.Fatal("未返回清单")
	}
	names := make(map[string]ResourceInfo, len(infos))
	for _, info := range infos {
		names[info.Name] = info
	}
	if info, ok := names["manifest.json"]; !ok || !info.Generated {
		t.Fatalf("缺少生成的 manifest.json：%+v", infos)
	}
	if info, ok := names["assets/notes.txt"]; !ok || info.Generated || info.Size != 5 {
		t.Fatalf("显式资源 = %+v, %v", info, ok)
	}
	if !strings.Contains(FormatResourceList(infos), "assets/notes.txt") {
		t.Fatalf("格式化输出缺少资源：%s", FormatResourceList(infos))
	}
}

// TestInspectResourcesRejectsConflict 验证与生成文件冲突的资源被拒绝。
func TestInspectResourcesRejectsConflict(t *testing.T) {
	dir, _ := createTestProject(t)
	if err := os.WriteFile(filepath.Join(dir, "bundle.js"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InspectResources(context.Background(), dir, PackOptions{
		Source: DefaultSource, Resources: []string{"bundle.js"}, Policy: testPolicy(),
	}); err == nil {
		t.Fatal("与 bundle 冲突的资源未被拒绝")
	}
}
