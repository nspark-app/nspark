// Package tsxtypes writes the TypeScript declarations a plugin project's
// editor uses for nsgo and nsgo/ui.
package tsxtypes

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/nsgo/tsx"
	_ "github.com/nsgo-dev/nsgo/tsx/ui"
)

// TSConfig is the project-level config that extends NSGo's generated one.
const TSConfig = `{
  "extends": "./.nsgo/tsconfig.json",
  "include": ["**/*.ts", "**/*.tsx"]
}
`

// TitleSearchDeclarations 仅描述 raw host 协议 DTO，不注册或声明运行时 JS 函数。
// 插件用 import type 从 nspark/title-search 取类型，调用与监听仍使用 nsgo 的 host。
const TitleSearchDeclarations = `// NSpark 标题栏搜索 v1，仅类型声明；没有对应的运行时 JS 模块。
export type TitleSearchMethod = "titleSearch.configure" | "titleSearch.read" | "titleSearch.setText";
export type TitleSearchEventName = "titleSearch.query" | "titleSearch.submit";

/** placeholder 最多 128 Unicode 码点；visible 缺省 true，不清文本也不请求焦点。 */
export interface TitleSearchConfigureRequest {
  version: 1;
  placeholder: string;
  visible?: boolean;
}
export interface TitleSearchReadRequest { version: 1 }
/** text 最多 4096 Unicode 码点；不伪造用户编辑或提交事件。 */
export interface TitleSearchSetTextRequest { version: 1; text: string }
export interface TitleSearchState {
  version: 1;
  text: string;
  query: string;
  composing: boolean;
  placeholder: string;
  visible: boolean;
}
/** query 只含完成编辑的文本；submit 是明确提交，IME 组合期不发这两类事件。 */
export interface TitleSearchEvent { version: 1; text: string; query: string }
export interface TitleSearchRequests {
  "titleSearch.configure": TitleSearchConfigureRequest;
  "titleSearch.read": TitleSearchReadRequest;
  "titleSearch.setText": TitleSearchSetTextRequest;
}
`

// DynamicSearchDeclarations 描述 mainPush 动态搜索 v1 的 raw host 协议。
// 插件仍使用 nsgo 的 host.on/host.call；这里只声明事件、方法与载荷类型。
const DynamicSearchDeclarations = `// NSpark 动态搜索 v1，仅类型声明；没有对应的运行时 JS 模块。
export type DynamicSearchMethod = "plugin.search.results" | "plugin.search.selectResult";
export type DynamicSearchEventName = "plugin.search.query" | "plugin.search.select";

/** requestId 由宿主生成，插件只能原样回显；query 最多 4096 Unicode 码点。 */
export interface DynamicSearchQuery {
  version: 1;
  requestId: string;
  code?: string;
  type: string;
  query: string;
}
/** id 在同一次响应内唯一可省略；title 非空，最多 256 码点；subtitle 最多 512 码点。 */
export interface DynamicSearchItem {
  id?: string;
  title: string;
  subtitle?: string;
}
/** 单次最多 20 项、64 KiB；未知字段与超限响应会被拒绝。 */
export interface DynamicSearchResultsRequest {
  version: 1;
  requestId: string;
  results: DynamicSearchItem[];
}
export interface DynamicSearchResultsReply { version: 1; accepted: boolean }
export interface DynamicSearchSelectEvent {
  version: 1;
  requestId: string;
  code?: string;
  item: DynamicSearchItem;
}
/** enter 为真时宿主在插件页面打开入口并携带本次选中项。 */
export interface DynamicSearchSelectResultRequest {
  version: 1;
  requestId: string;
  enter: boolean;
}
export interface DynamicSearchSelectReply { version: 1; accepted: boolean }
export interface DynamicSearchRequests {
  "plugin.search.results": DynamicSearchResultsRequest;
  "plugin.search.selectResult": DynamicSearchSelectResultRequest;
}
/** plugin.entry 输入中的 dynamic 字段；只在由动态结果进入页面时出现。 */
export interface EntryDynamicSelection {
  requestId: string;
  itemId?: string;
  title: string;
  subtitle?: string;
}
`

// EntryDeclarations 描述插件入口查询、单例重入和无界面任务完成的 raw Host 协议。
const EntryDeclarations = `// NSpark 插件入口 v1，仅类型声明；调用与监听仍使用 nsgo 的 host。
import type { EntryDynamicSelection } from "./dynamic-search";

export type EntryMethod = "plugin.entry" | "plugin.entry.complete";
export type EntryUpdateEventName = "plugin.entry.update";
/** 仅 mode=none 的一次性入口可调用；必须在任务完成后最后调用。 */
export interface PluginEntryCompleteReply { version: 1; completed: true }
export interface EntryInputFile {
  name: string;
  path: string;
  directory?: boolean;
}
export interface PluginEntryInput {
  text?: string;
  /** PNG 的标准 Base64。 */
  image?: string;
  files?: EntryInputFile[];
  dynamic?: EntryDynamicSelection;
}
export interface PluginEntryInfo {
  code: string;
  params?: Record<string, string>;
  input?: PluginEntryInput;
}
/** 显式 singleton 插件重入时发送；加载期间重复重入只发送最新载荷。 */
export interface PluginEntryUpdate extends PluginEntryInfo { version: 1 }
`

// FilesystemDeclarations 只描述通用文件 Host API 的 raw DTO，不提供 JS 文件操作函数。
const FilesystemDeclarations = `// NSpark 通用文件访问 v1，仅类型声明；调用仍通过 nsgo 的 host.call。
export type FilesystemMethod = "filesystem.read" | "filesystem.write" | "filesystem.pick" | "filesystem.save";
export type FilesystemEncoding = "utf8" | "base64";
export interface FilesystemReadRequest {
  version: 1;
  path: string;
  /** 缺省为 32 MiB；0 表示使用默认上限。 */
  maxBytes?: number;
}
export interface FilesystemReadResponse {
  version: 1;
  /** 文件原始字节的标准 Base64。 */
  data: string;
  bytes: number;
}
export interface FilesystemWriteRequest {
  version: 1;
  path: string;
  data: string;
  /** 缺省 utf8；base64 用于二进制数据。单次原始数据最多 32 MiB。 */
  encoding?: FilesystemEncoding;
}
export interface FilesystemWriteResponse { version: 1; bytes: number }
export interface FilesystemPickRequest {
  version: 1;
  multiple?: boolean;
  /** MIME 类型、image/* 这样的类型族，或 .txt 这样的扩展名。 */
  types?: string[];
  typesName?: string;
  title?: string;
  button?: string;
  /** 所有选中文件共用的字节上限，默认 32 MiB。 */
  maxBytes?: number;
}
export interface FilesystemPickedFile { name: string; mime: string; data: string; bytes: number }
export interface FilesystemPickResponse { version: 1; canceled?: boolean; files?: FilesystemPickedFile[] }
export interface FilesystemSaveRequest { version: 1; name: string; mime?: string; data: string }
export interface FilesystemSaveResponse { version: 1; saved: boolean; bytes: number }
export interface FilesystemRequests {
  "filesystem.read": FilesystemReadRequest;
  "filesystem.write": FilesystemWriteRequest;
  "filesystem.pick": FilesystemPickRequest;
  "filesystem.save": FilesystemSaveRequest;
}
export interface FilesystemResponses {
  "filesystem.read": FilesystemReadResponse;
  "filesystem.write": FilesystemWriteResponse;
  "filesystem.pick": FilesystemPickResponse;
  "filesystem.save": FilesystemSaveResponse;
}
// filesystem.pick/save use system dialogs; read/write still accept absolute paths and do not form a path ACL.
`

// ResourceDeclarations 只描述当前插件包内资源的 raw Host DTO，不提供 JS 文件操作函数。
const ResourceDeclarations = `// NSpark 插件包内资源读取 v1，仅类型声明；调用仍通过 nsgo 的 host.call。
export type ResourceMethod = "plugin.resource.read";
export interface ResourceReadRequest {
  version: 1;
  /** 包内规范相对文件路径，不是 URI，也不接受绝对路径或路径穿越。 */
  path: string;
  /** 缺省为 16 MiB；0 表示使用默认上限。 */
  maxBytes?: number;
}
export interface ResourceReadResponse {
  version: 1;
  /** 资源原始字节的标准 Base64；空文件返回空字符串。 */
  data: string;
  bytes: number;
}
export interface ResourceRequests {
  "plugin.resource.read": ResourceReadRequest;
}
// 只读取当前插件已安装版本，不返回安装路径、文件句柄或资源元数据。
`

// WebsocketDeclarations 描述 network 能力控制的原生 WebSocket DTO。
const WebsocketDeclarations = `// NSpark WebSocket 调试 v1；调用仍通过 nsgo 的 host.call。
export type WebsocketMethod = "websocket.connect" | "websocket.send" | "websocket.close";
export interface WebsocketConnectRequest { version: 1; url: string; origin?: string; protocols?: string[] }
export interface WebsocketConnectResponse { version: 1; connected: boolean }
export interface WebsocketSendRequest { version: 1; data: string }
export interface WebsocketSendResponse { version: 1; sent: number }
export interface WebsocketCloseRequest { version: 1 }
export interface WebsocketCloseResponse { version: 1; closed: boolean }
export interface WebsocketEvent { version: 1; type: "message" | "binary" | "closed"; data?: string }
export interface WebsocketRequests {
  "websocket.connect": WebsocketConnectRequest;
  "websocket.send": WebsocketSendRequest;
  "websocket.close": WebsocketCloseRequest;
}
// websocket.connect/send/close 仅在清单声明并获得 network capability 后开放；单条消息上限 1 MiB。
`

// PluginStorageDeclarations 描述按插件身份隔离的持久化 KV Host DTO。
const PluginStorageDeclarations = `// NSpark 插件持久化 KV v1，仅类型声明；调用仍通过 nsgo 的 host.call。
export type PluginStorageMethod =
  | "plugin.storage.getItem"
  | "plugin.storage.setItem"
  | "plugin.storage.removeItem"
  | "plugin.storage.keys"
  | "plugin.storage.clear"
  | "plugin.storage.getTempDirectory";
export interface PluginStorageGetTempDirectoryRequest { version: 1 }
/** 按插件身份共享的临时目录；正常关闭宿主或卸载清理，不得用于持久化。
 * 查询目录不授予 filesystem.read/write 能力；受控迁移会话不提供此方法。
 */
export interface PluginStorageGetTempDirectoryResponse { version: 1; path: string }
export interface PluginStorageGetItemRequest { version: 1; key: string }
export interface PluginStorageGetItemResponse {
  version: 1;
  found: boolean;
  value: string;
}
export interface PluginStorageSetItemRequest { version: 1; key: string; value: string }
export interface PluginStorageRemoveItemRequest { version: 1; key: string }
export interface PluginStorageKeysRequest { version: 1 }
export interface PluginStorageKeysResponse { version: 1; keys: string[] }
export interface PluginStorageClearRequest { version: 1 }
export interface PluginStorageMutationResponse { version: 1 }
export interface PluginStorageRequests {
  "plugin.storage.getItem": PluginStorageGetItemRequest;
  "plugin.storage.setItem": PluginStorageSetItemRequest;
  "plugin.storage.removeItem": PluginStorageRemoveItemRequest;
  "plugin.storage.keys": PluginStorageKeysRequest;
  "plugin.storage.clear": PluginStorageClearRequest;
  "plugin.storage.getTempDirectory": PluginStorageGetTempDirectoryRequest;
}
// namespace 由宿主会话绑定；getItem 未命中时 found=false，keys 按 UTF-8 字节序排序。
`

// WindowDeclarations 描述宿主管理的原生子窗口 raw Host DTO。
const WindowDeclarations = `// NSpark 宿主管理的原生子窗口 v1，仅类型声明；调用仍通过 nsgo 的 host.call。
export type WindowMethod = "window.create" | "window.manage";
export type WindowOperation = "show" | "hide" | "focus" | "close";
export interface WindowCreateRequest {
  version: 1;
  title?: string;
  width?: number;
  height?: number;
  parentId?: string;
  hidden?: boolean;
  /** bundle 中导出的 TSX 组件名；必须提供以避免重复执行整包入口。 */
  export: string;
  props?: Record<string, unknown>;
}
export interface WindowCreateResponse { version: 1; windowId: string }
export interface WindowManageRequest {
  version: 1;
  windowId: string;
  operation: WindowOperation;
}
export interface WindowManageResponse { version: 1; windowId: string; closed: boolean }
export interface WindowRequests {
  "window.create": WindowCreateRequest;
  "window.manage": WindowManageRequest;
}
// windowId 是宿主生成的不透明 ID；插件不能访问 NSGo Window 或 OS 句柄。
`

// ProcessDeclarations 描述宿主受控辅助程序启动 raw Host DTO。
const ProcessDeclarations = `// NSpark 宿主受控辅助程序 v1，仅类型声明；调用仍通过 nsgo 的 host.call。
export type ProcessMethod = "process.launch" | "process.wait" | "process.query";
export interface ProcessLaunchRequest {
  version: 1;
  /** manifest.json 中登记的辅助程序 id。 */
  processId: string;
  args?: string[];
}
export interface ProcessLaunchResponse {
  version: 1;
  /** 后续 process.wait 使用的宿主不透明句柄。 */
  processId: string;
  pid: number;
}
export interface ProcessWaitRequest {
  version: 1;
  /** process.launch 响应中的宿主不透明句柄。 */
  processId: string;
  timeoutMs?: number;
}
export interface ProcessWaitResponse { version: 1; processId: string; exited: boolean; exitCode: number }
/** 仅需 process.query，使用清单登记的程序 id，参数限制与启动请求相同。 */
export type ProcessQueryRequest = ProcessLaunchRequest;
export interface ProcessQueryResponse {
  version: 1;
  /** 最多 16 MiB 的 UTF-8 标准输出，宿主丢弃标准错误。 */
  stdout: string;
  exitCode: number;
}
export interface ProcessRequests {
  "process.launch": ProcessLaunchRequest;
  "process.wait": ProcessWaitRequest;
  "process.query": ProcessQueryRequest;
}
// 请求 processId 按方法区分清单 ID 与宿主不透明句柄；不暴露进程对象或 OS 句柄。
`

// Sync writes .nsgo/types and .nsgo/tsconfig.json, and creates the project
// tsconfig.json when absent. It returns whether the project config was created.
func Sync(directory string) (created bool, err error) {
	root, err := cleanProjectDir(directory)
	if err != nil {
		return false, err
	}
	if err := tsx.WriteDeclarations(filepath.Join(root, ".nsgo")); err != nil {
		return false, fmt.Errorf("write types: %w", err)
	}
	dtoDirectory := filepath.Join(root, ".nsgo", "types", "nspark")
	if err := os.MkdirAll(dtoDirectory, 0o755); err != nil {
		return false, fmt.Errorf("create title search types directory: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "title-search.d.ts"), []byte(TitleSearchDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write title search types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "dynamic-search.d.ts"), []byte(DynamicSearchDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write dynamic search types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "entry.d.ts"), []byte(EntryDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write entry types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "filesystem.d.ts"), []byte(FilesystemDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write filesystem types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "resource.d.ts"), []byte(ResourceDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write resource types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "websocket.d.ts"), []byte(WebsocketDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write WebSocket types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "storage.d.ts"), []byte(PluginStorageDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write plugin storage types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "window.d.ts"), []byte(WindowDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write window types: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dtoDirectory, "process.d.ts"), []byte(ProcessDeclarations), 0o644); err != nil {
		return false, fmt.Errorf("write process types: %w", err)
	}

	config := filepath.Join(root, "tsconfig.json")
	file, err := os.OpenFile(config, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create tsconfig.json: %w", err)
	}

	written, writeErr := io.WriteString(file, TSConfig)
	if writeErr == nil && written != len(TSConfig) {
		writeErr = io.ErrShortWrite
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return true, fmt.Errorf("write tsconfig.json: %w", err)
	}

	return true, nil
}

// cleanProjectDir 校验并返回现有项目目录的绝对路径。
func cleanProjectDir(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", errors.New("project directory is empty")
	}
	abs, err := filepath.Abs(filepath.Clean(directory))
	if err != nil {
		return "", fmt.Errorf("invalid project directory %q: %w", directory, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("invalid project directory %q: %w", directory, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("invalid project directory %q: not a directory", directory)
	}

	return abs, nil
}
