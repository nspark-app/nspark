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
		filepath.Join(".nsgo", "types", "nspark", "title-search.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "dynamic-search.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "entry.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "filesystem.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "resource.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "websocket.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "storage.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "window.d.ts"),
		filepath.Join(".nsgo", "types", "nspark", "process.d.ts"),
	} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
	websocket, err := os.ReadFile(filepath.Join(dir, ".nsgo", "types", "nspark", "websocket.d.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"websocket.connect"`, `"websocket.send"`, `"websocket.close"`, `type: "message" | "binary" | "closed"`, "1 MiB"} {
		if !strings.Contains(string(websocket), want) {
			t.Errorf("WebSocket declarations missing %q", want)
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

func TestSyncWritesPluginStorageDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "storage.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"plugin.storage.getItem"`, `"plugin.storage.setItem"`, `"plugin.storage.removeItem"`,
		`"plugin.storage.keys"`, `"plugin.storage.clear"`, "version: 1", "found: boolean",
		`"plugin.storage.getTempDirectory"`, "PluginStorageGetTempDirectoryResponse", "path: string",
		"keys: string[]", "namespace 由宿主会话绑定", "按 UTF-8 字节序排序",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
}

// TestSyncWritesFilesystemDTO 验证文件 Host 类型描述和边界与实现合同一致。
func TestSyncWritesFilesystemDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "filesystem.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"filesystem.read"`, `"filesystem.write"`, `"filesystem.pick"`, `"filesystem.save"`, "version: 1", "maxBytes?: number",
		"FilesystemPickRequest", "FilesystemSaveResponse", "base64", "32 MiB", "absolute paths", "bytes: number",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
}

func TestSyncWritesResourceDTO(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".nsgo", "types", "nspark", "resource.d.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"plugin.resource.read"`, "version: 1", "maxBytes?: number", "16 MiB", "标准 Base64",
		"已安装版本", "文件句柄",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
}

// TestSyncWritesTitleSearchDTO 验证声明只包含真实 raw host 协议的类型。
func TestSyncWritesTitleSearchDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "title-search.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"titleSearch.configure"`, `"titleSearch.read"`, `"titleSearch.setText"`,
		`"titleSearch.query"`, `"titleSearch.submit"`, "version: 1", "visible?: boolean",
		"composing: boolean", "128 Unicode", "4096 Unicode",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "register", "function(", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
	if err := os.WriteFile(path, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if created, err := Sync(dir); err != nil || created {
		t.Fatalf("repeat Sync = %v, %v", created, err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != TitleSearchDeclarations {
		t.Fatalf("repeat Sync did not refresh DTO: %v", err)
	}
}

// TestSyncWritesDynamicSearchDTO 验证动态搜索声明覆盖事件、方法与选择载荷。
func TestSyncWritesDynamicSearchDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "dynamic-search.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"plugin.search.query"`, `"plugin.search.select"`, `"plugin.search.results"`,
		`"plugin.search.selectResult"`, "version: 1", "accepted: boolean", "enter: boolean",
		"requestId: string", "EntryDynamicSelection", "最多 20 项",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "function(", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
}

func TestSyncWritesEntryDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "entry.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"plugin.entry"`, `"plugin.entry.complete"`, `"plugin.entry.update"`, "version: 1", "PluginEntryInfo",
		"PluginEntryCompleteReply", "PluginEntryUpdate", "dynamic?: EntryDynamicSelection", "mode=none",
		`import type { EntryDynamicSelection } from "./dynamic-search";`,
		"加载期间重复重入只发送最新载荷",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("entry declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
		}
	}
}

func TestSyncWritesProcessDTO(t *testing.T) {
	dir := t.TempDir()
	if _, err := Sync(dir); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, ".nsgo", "types", "nspark", "process.d.ts")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"process.launch"`, `"process.wait"`, "processId: string", "args?: string[]",
		"pid: number", "timeoutMs?: number", "exitCode: number", "宿主不透明句柄",
		`"process.query": ProcessQueryRequest`, "ProcessQueryRequest = ProcessLaunchRequest",
		"ProcessQueryResponse", "stdout: string", "16 MiB",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("declarations missing %q", want)
		}
	}
	for _, forbidden := range []string{"export declare", "declare module", "host.call("} {
		if strings.Contains(string(data), forbidden) {
			t.Errorf("declarations promise runtime code: %q", forbidden)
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
