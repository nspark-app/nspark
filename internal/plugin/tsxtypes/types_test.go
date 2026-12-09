package tsxtypes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSyncWritesEditorTypes 验证 NSGo 与 nsgo/ui 的声明及工程配置已生成。
func TestSyncWritesEditorTypes(t *testing.T) {
	dir := t.TempDir()

	created, err := Sync(dir)
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if !created {
		t.Fatal("Sync() did not create tsconfig.json")
	}

	for _, name := range []string{
		"tsconfig.json",
		filepath.Join(".nsgo", "tsconfig.json"),
		filepath.Join(".nsgo", "types", "nsgo", "index.d.ts"),
		filepath.Join(".nsgo", "types", "nsgo", "base.d.ts"),
		filepath.Join(".nsgo", "types", "nsgo", "ui.d.ts"),
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}

	config, err := os.ReadFile(filepath.Join(dir, "tsconfig.json"))
	if err != nil {
		t.Fatalf("ReadFile(tsconfig.json) error = %v", err)
	}
	if !strings.Contains(string(config), "./.nsgo/tsconfig.json") {
		t.Fatalf("tsconfig.json does not extend NSGo's:\n%s", config)
	}

	ui, err := os.ReadFile(filepath.Join(dir, ".nsgo", "types", "nsgo", "ui.d.ts"))
	if err != nil {
		t.Fatalf("ReadFile(ui.d.ts) error = %v", err)
	}
	for _, want := range []string{
		"export interface InputProps",
		"onChange?: (e: { value: string }) => void;",
		"export declare const Button",
		"export declare const Switch",
	} {
		if !strings.Contains(string(ui), want) {
			t.Fatalf("ui.d.ts missing %q", want)
		}
	}
}

// TestSyncPreservesExistingConfig 验证已有工程配置不会被子命令覆盖。
func TestSyncPreservesExistingConfig(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "tsconfig.json")
	if err := os.WriteFile(config, []byte("{\"custom\":true}\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(tsconfig.json) error = %v", err)
	}

	created, err := Sync(dir)
	if err != nil {
		t.Fatalf("Sync() error = %v", err)
	}
	if created {
		t.Fatal("Sync() reported creating an existing tsconfig.json")
	}
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatalf("ReadFile(tsconfig.json) error = %v", err)
	}
	if string(data) != "{\"custom\":true}\n" {
		t.Fatalf("existing tsconfig.json changed: %q", data)
	}
}

// TestSyncRejectsMissingDirectory 验证无效目录不会生成文件。
func TestSyncRejectsMissingDirectory(t *testing.T) {
	if _, err := Sync(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("Sync() error = nil")
	}
}

// TestSyncRejectsEmptyDirectory 验证空目录不会把声明写到当前工作目录。
func TestSyncRejectsEmptyDirectory(t *testing.T) {
	for _, directory := range []string{"", "   "} {
		if _, err := Sync(directory); err == nil {
			t.Fatalf("Sync(%q) error = nil", directory)
		}
	}
}
