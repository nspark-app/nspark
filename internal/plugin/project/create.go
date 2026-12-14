package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// tsxFormat 是最小原生 TSX 界面模板，不调用任何宿主敏感能力。
//
// 显示名称通过 %s 注入为 JavaScript 字符串常量，避免把调用方文本直接拼进
// JSX 文本节点而产生标签或实体歧义。
const tsxFormat = `import { mount, Text, View } from "nsgo";

const pluginName = %s;

// 最小原生 TSX 界面：只渲染插件名称，不调用宿主敏感能力。
function App() {
  return (
    <View class="flex-1 gap-3 p-4">
      <Text>{pluginName}</Text>
    </View>
  );
}

mount(App);
`

// gitignoreTemplate 只忽略本项目生成物和本地缓存，不修改宿主仓库规则。
const gitignoreTemplate = `# 本地生成的插件包
*.nspp
# 构建与临时产物
dist/
nspark-pack-*/
# 本地缓存与依赖
.nspark-cache/
node_modules/
# 编辑器类型声明与工具缓存
.nsgo/
`

// ciWorkflowTemplate 只给发布任务写权限，发布时直接取回已校验的产物。
const ciWorkflowTemplate = `name: Release plugin package

on:
  pull_request:
  push:
    branches:
      - "**"
    tags:
      - "v*"

permissions:
  contents: read

jobs:
  verify:
    runs-on: windows-latest
    steps:
      - uses: actions/checkout@v4
        with:
          persist-credentials: false
      - uses: actions/setup-go@v5
        with:
          go-version: "1.27.4"
          cache: false
      - name: Install nspark-dev
        run: go install github.com/nspark-dev/nspark/cmd/nspark-dev@latest
      - name: Prepare output directory
        run: New-Item -ItemType Directory -Path dist -Force | Out-Null
      - name: Pack plugin
        run: nspark-dev pack%[1]s%[2]s -output dist/plugin.nspp .
      - name: Check package
        shell: pwsh
        run: |
          $tagArgs = @()
          if ($env:GITHUB_REF_TYPE -ceq 'tag') {
            $tagArgs = @('-release-tag', $env:GITHUB_REF_NAME)
          }
          nspark-dev check -host-api 1 -nsgo 0.5.0%[1]s @tagArgs dist/plugin.nspp
      - name: Test installation
        run: nspark-dev test-install -host-api 1 -nsgo 0.5.0%[1]s dist/plugin.nspp
      - uses: actions/upload-artifact@v4
        if: github.event_name == 'push' && github.ref_type == 'tag'
        with:
          name: plugin-package
          path: dist/plugin.nspp
          if-no-files-found: error

  release:
    needs: verify
    if: github.event_name == 'push' && github.ref_type == 'tag'
    permissions:
      contents: write
    runs-on: windows-latest
    steps:
      - uses: actions/download-artifact@v4
        with:
          name: plugin-package
          path: dist
      - name: Publish release asset
        uses: softprops/action-gh-release@v2
        with:
          files: dist/plugin.nspp
          fail_on_unmatched_files: true
`

// tsconfigTemplate 让编辑器继承 nspark-dev types 生成的 NSGo 声明。
const tsconfigTemplate = `{
  "extends": "./.nsgo/tsconfig.json",
  "include": ["**/*.ts", "**/*.tsx"]
}
`

// readmeFormat 说明本地命令与当前未实现边界。
const readmeFormat = `# %[1]s

NSpark 插件项目，使用 NSGo 0.5.0 运行时与 Host API %[2]d。

%[3]s

## 文件

- manifest.json：插件清单，entry 为 bundle.js。
- src/main.tsx：原生 TSX 界面源码。
- tsconfig.json：TypeScript 工程配置，继承 .nsgo/tsconfig.json。
- .github/workflows/release.yml：在分支和 PR 中校验插件，推送 v* 标签时发布 .nspp。
- bundle.js：由 pack 编译生成的包内入口，不单独写回源码文件，不应手工维护。

manifest.json 的 category 描述插件分类，是可选字符串，最多 32 个 Unicode 字符。
可填写“效率工具”“开发工具”或自定义分类；缺失或空值保持未分类，供宿主归入
“未分类”。nspark-dev create 默认填写“其他工具”，可用 -category 指定或留空。

可选字段 singleton: true 表示同一插件只保留一个运行实例；再次打开时聚焦已有
实例，并通过 host.on("plugin.entry.update", handler) 收到最新的 { version, code,
params, input }。加载期间重复重入只发送最新载荷。缺省为 false，保持默认多实例。

可选数组 entries 在一个包内声明多个功能入口：每项包含包内唯一的 code、
title，以及可选的 type、keywords 和 params。type 支持 text（默认）、img
（接收剪贴板图片）、files（接收文件/目录，可配 extensions、fileType、
minLength、maxLength）、over（任意文本，可用 exclude 排除）和 regex（文本
满足 regex 表达式）。regex 和 exclude 接受 ZTools 风格的 /表达式/标志 或
裸 RE2 表达式；i、m、s 生效，d、g、u、y 忽略，其它标志在安装时拒绝。
内容入口按剪贴板文字或当前查询文本匹配，不进入普通名称搜索。宿主为每个入口
生成独立搜索结果，打开的是同一插件包。以具体入口打开时，插件可通过
host.call("plugin.entry") 读取 { code, params, input }；input 在图片/文件
匹配打开时包含 Base64 图片或文件列表，在 over/regex 匹配打开时包含命中的
文本 text。显式 singleton 插件也可在整包入口读取当前入口信息。入口声明
mainPush: true 时参与动态搜索：
静态列表不展示，宿主按输入异步查询隐藏会话。

可选数组 capabilities 声明插件需要的宿主能力：plugin.storage 使用按插件 ID
隔离、同插件实例共享的持久化 KV Host API；network 允许 fetch 访问网络；system.openURL 允许用系统默认
处理程序打开 http、https 和 mailto 链接；filesystem.read 与 filesystem.write
分别允许按绝对路径读取或原子写入普通文件。文件 API 单次最多 32 MiB，每个会话
最多 4 项并发操作；window.create/manage 允许宿主创建并管理插件子窗口；process.launch
与 process.query 允许宿主启动清单登记的包内辅助程序或执行受限查询；不提供逐路径 ACL 或 OS 沙箱。动态搜索隐藏会话不授予这些能力。
backgroundRunning 允许内嵌页面在隐藏恢复期内继续调度定时器和动画帧。恢复期满、
用户按 Esc 或宿主退出仍会结束会话。开发窗口无法模拟这一隐藏策略。
plugin.resource 允许读取当前已安装版本随包携带的资源，例如 assets/example.txt；
它不访问用户指定文件，也不返回安装路径。请求通过 nspark/resource 的类型声明和
host.call("plugin.resource.read", { version: 1, path: "assets/example.txt" }) 发起，
单次最多 16 MiB，返回标准 Base64 和字节数。
安装预览会展示能力声明并要求确认。文件读写、辅助程序启动与查询首次调用时分别确认。用户
可在设置中查看、撤销或重新授权，重启插件后生效。未声明或已撤销时运行时拒绝
对应调用，但这不构成操作系统级隔离。

nspark-dev pack、check 与 test-install 默认不声明任何能力。清单新增能力后，需要为
每项重复传递 -capability <名称>，例如 -capability network，否则校验会按主机
不支持该能力拒绝。例如，声明 filesystem.read 与 filesystem.write 时，校验需
重复传入对应的 -capability 参数。请同步更新 CI 命令和下方的市场权限摘要。

## 编辑器类型提示

项目创建时已生成 .nsgo/types；GoLand 和 VS Code 会据此解析 nsgo、nsgo/ui
等模块的类型提示。依赖或 NSGo 版本变化后重新运行：

    nspark-dev types .

## 本地命令

    nspark-dev run .
    nspark-dev types .
    nspark-dev pack%[4]s%[6]s -output plugin.nspp .
    nspark-dev check -host-api %[2]d -nsgo 0.5.0%[4]s plugin.nspp
    nspark-dev test-install -host-api %[2]d -nsgo 0.5.0%[4]s plugin.nspp

nspark-dev preview . 仅适用于未声明能力的项目。声明普通文本界面入口后，
可用 nspark-dev run -entry <code> . 选择入口。开发窗口不授予插件能力。
pack 固定使用本轮支持的 Host API 1 与 NSGo 0.5.0。
需要显式携带辅助文件时，重复使用 -resource <根内规范相对路径>；图标会被
pack 自动收集。

## 持久化插件数据（plugin.storage）

只有在 manifest 的 capabilities 声明 plugin.storage 且用户授权后，插件才能调用存储方法。
数据按插件 ID 隔离，同一插件的多个实例共享；NSGo 自带的 Storage 在插件运行时禁用。
调用使用 nsgo 的 host.call，下面是读取和写入字符串键值的示例：

    const item = await host.call("plugin.storage.getItem", { version: 1, key: "theme" })
    if (!item.found) {
      await host.call("plugin.storage.setItem", { version: 1, key: "theme", value: "dark" })
    }

getItem 返回 { version, found, value }；键不存在时 found 为 false。setItem、removeItem
和 clear 返回 { version }；keys 返回按 UTF-8 字节序排序的 { version, keys }。
clear 只清空该插件的 KV，不影响其他插件或该插件的其他持久化数据。写入成功返回时已提交到本地存储。

## 辅助程序查询（process.query）

将可信的 Windows 辅助程序登记到清单 processes，并用 pack -resource 显式打包。
只需要调用并读取结果时，单独声明 process.query 即可。用清单中的 id 调用，例如

    const result = await host.call("process.query", { version: 1, processId: "helper", args: ["--version"] })

返回 { version, stdout, exitCode }，非零退出码需由插件处理。stdout 必须为 UTF-8，
上限 16 MiB，stderr 不返回。单次查询限时 20 秒，包含首次授权等待。辅助程序以当前用户
权限运行。nspark/process 仅提供类型声明，使用 import type 引入。

## 标题栏搜索（宿主 v1 UI 桥）

在 NSpark 安装运行时可以使用 nsgo 的 host 配置当前页面标题栏：

    host.call("titleSearch.configure", { version: 1, placeholder: "搜索当前页面…" })
    const remove = host.on("titleSearch.query", event => { /* 用 event.query 筛选正文 */ })
    host.on("titleSearch.submit", event => { /* 用户按 Enter 明确提交 */ })

placeholder 上限 128 个 Unicode 码点；visible 可选、默认 true。configure 不清文本、不抢焦点。
read 返回文本、完成编辑的 query、composing 和配置；setText 允许程序设置最多 4096 个码点的文本，
但不伪造用户查询/提交。IME 组合期间只跟随文本，不发布 query/submit；查询在下一显示帧收敛。
监听返回解除函数，组件清理时调用；实例结束自动移除 Host handlers 和监听。

nspark/title-search 仅提供 types 生成的 DTO，用 import type 引入，没有对应的运行时模块。
` + "`nspark-dev preview`" + ` 提供受限 Host，只开放标题栏搜索桥；不会授予插件清单能力或其它 Host API。
host.available() 只表示当前作用域绑定了 Host，不代表每个 Host 方法都可用。

## 动态搜索（mainPush）

入口声明 mainPush: true 后，宿主在输入匹配该入口标题或关键词时，把当前查询
异步发送给插件的隐藏会话；插件用 host.on 监听并交回结果：

    host.on("plugin.search.query", query => {
      host.call("plugin.search.results", {
        version: 1,
        requestId: query.requestId,
        results: [{ id: "unique-id", title: "结果标题", subtitle: "可选说明" }]
      })
    })
    host.on("plugin.search.select", selection => {
      // selection.item 是用户选中的原结果；处理后可决定是否进入插件页面
      host.call("plugin.search.selectResult", {
        version: 1, requestId: selection.requestId, enter: true
      })
    })

requestId 由宿主生成且只能原样回显；入口 code 在 query.code 中给出。单次最多
20 项、64 KiB，标题非空且最多 256 个 Unicode 码点，副标题最多 512 个。
宿主对输入做 300 ms 去抖，单次查询约 3 秒超时；旧查询的迟到结果不会覆盖新查询，
失败或超时只影响该入口。enter 为真时宿主打开该入口页面，插件可通过
host.call("plugin.entry") 的 input.dynamic 读取 requestId、itemId、title 与 subtitle。
动态搜索不授予文件、网络或存储能力；nspark/dynamic-search 仅提供 types
生成的 DTO，没有对应的运行时模块。

### 一次性无界面入口

在 entries 项中设置 mode: "none" 可声明一次性无界面入口；未知 mode 与
mainPush: true 组合会被拒绝。用户选择搜索结果后，宿主在不显示插件页面的隐藏
窗口中运行 bundle，最多 30 秒、最多并发 4 项。任务完成后最后调用：

    host.post("plugin.entry.complete")

超时、插件关闭、禁用、卸载、安装事务变化或宿主退出都会结束任务。该入口不提供
持续后台服务；无界面模式不会绕过 capability 授权，也不代表 OS 强隔离。

## GitHub 第三方发现

符合以下条件的仓库可由 NSpark 插件市场发现：添加 GitHub topic nspark-plugin、在仓库根 README.md 添加唯一的 nspark-plugin 元数据 fence，并发布包含 .nspp 资产的正式 GitHub Release。

` + "```nspark-plugin\n%[5]s\n```\n" + `
id 必须与 Release 包内的 manifest.json 一致；可选 releaseAsset 指定精确资产名，省略时选最新正式 Release 中首个 .nspp 资产。发现结果标为“第三方 · 未验证”；安装仍由 NSpark 本地校验包内容和清单，不代表代码通过安全审查。

## CI 发布

推送分支、提交 PR 或推送 v* 标签时，工作流安装 nspark-dev，运行 pack、check
和不执行插件代码的 test-install。仅推送 v* 标签时发布，check 会用 -release-tag
核对标签是否等于小写 v 加包内完整版本，包括预发布和构建标识。例如清单版本为
0.1.0 时推送 v0.1.0。校验失败会阻止发布。

仅发布任务拥有仓库内容写权限，直接上传已校验的 dist/plugin.nspp 作为 GitHub
Release 资产，无需插件签名密钥。改名时请同步修改工作流和上方的 releaseAsset。

## 当前边界

- 本文的调用示例须按需声明并取得授权。声明能力的示例请打包并在正式宿主中安装验证。
- run 直接加载本地目录并支持热更新；-entry 只支持普通文本界面入口。
  开发窗口会明确标记开发模式，不授予文件、网络、存储、子窗口或辅助程序能力。
  入口 ID 或静态参数发生变化后需重启开发窗口。
- pack 只编译 -source 指定的源入口（默认 src/main.tsx），并显式收集图标与
  -resource 资源；manifest.json 的 entry 是编译后输出文件名，不是编译源。
  不会默认打包整个项目、.git 或 .env，但不会识别资源中隐藏的所有秘密。
- 不执行插件、bundle 或辅助程序，不签名，不生成 manifest.files 或哈希表。
- TSX 编译通过不等于原生界面运行通过；安装、加载和窗口行为由后续运行模块
  验收。Host API 数值是调用方选择的开发校验值，不表示宿主已发布该版本。
`

// Create 在不存在的新目录中创建最小 NSpark 插件项目。
//
// 父目录必须已经存在且不是链接，目标即使为空也拒绝覆盖。创建、检查与失败
// 清理都约束在已打开的父 os.Root 内：目录通过父根独占创建，文件通过子根的
// O_EXCL 写入；成功后关闭句柄。失败或取消只删除本次独占创建的子目录，清理
// 失败会与原始错误一起返回。
//
// 返回的清单来自 manifest.Parse 的独立解析结果，失败不返回成功清单。
func Create(ctx context.Context, directory string, options CreateOptions) (_ manifest.Manifest, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	target, err := cleanCreateTarget(directory)
	if err != nil {
		return manifest.Manifest{}, err
	}
	example, err := selectExample(options.Example)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if example.permission != "" && options.HostAPIVersion != SupportedHostAPIVersion {
		return manifest.Manifest{}, fmt.Errorf("%w: 权限示例仅支持 Host API %d", ErrInvalidOptions, SupportedHostAPIVersion)
	}
	data, parsed, err := createManifest(options, example)
	if err != nil {
		return manifest.Manifest{}, err
	}

	parent := filepath.Dir(target)
	name := filepath.Base(target)
	// 显式父目录必须存在且不是链接；中间祖先也不得是链接。
	if err := requireExistingDir(parent); err != nil {
		return manifest.Manifest{}, err
	}
	if err := requireNoLinkComponents(parent); err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: parent %q: %w", ErrInvalidTarget, parent, err)
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	// 创建、检查与失败清理都约束在这个已打开的父根内。
	parentRoot, err := os.OpenRoot(parent)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: open parent %q: %w", ErrInvalidTarget, parent, err)
	}
	parentClosed := false
	defer func() {
		if parentClosed {
			return
		}
		if closeErr := parentRoot.Close(); closeErr != nil {
			retErr = errors.Join(retErr,
				fmt.Errorf("%w: close parent %q: %w", ErrCleanup, parent, closeErr))
		}
	}()

	// 目标已存在（即使为空目录或链接）一律拒绝，不覆盖或接管。
	if _, statErr := parentRoot.Lstat(name); statErr == nil {
		return manifest.Manifest{}, fmt.Errorf("%w: %q", ErrTargetExists, target)
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return manifest.Manifest{}, fmt.Errorf("%w: stat %q: %w", ErrInvalidTarget, target, statErr)
	}
	if err := parentRoot.Mkdir(name, 0o755); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return manifest.Manifest{}, fmt.Errorf("%w: %q", ErrTargetExists, target)
		}

		return manifest.Manifest{}, fmt.Errorf("%w: create %q: %w", ErrInvalidTarget, target, err)
	}

	// 从这里开始，任何失败或取消都只回收本次在父根内独占创建的子目录。
	success := false
	defer func() {
		if success {
			return
		}
		if cleanupErr := parentRoot.RemoveAll(name); cleanupErr != nil {
			retErr = errors.Join(retErr,
				fmt.Errorf("%w: remove %q: %w", ErrCleanup, target, cleanupErr))
		}
	}()

	root, err := parentRoot.OpenRoot(name)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: open project root: %w", ErrInvalidTarget, err)
	}
	rootClosed := false
	defer func() {
		if rootClosed {
			return
		}
		if closeErr := root.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("%w: close project root: %w", ErrCleanup, closeErr))
		}
	}()

	if err := writeProject(root, data, parsed, example); err != nil {
		return manifest.Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	// 先显式关闭本次句柄，再宣告成功；关闭失败仍按失败清理新目录。
	closeErr := root.Close()
	rootClosed = true
	if closeErr != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: close project root: %w", ErrCleanup, closeErr)
	}
	success = true

	return parsed.Clone(), nil
}

// cleanCreateTarget 校验并返回目标目录的绝对清洁路径。
func cleanCreateTarget(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", fmt.Errorf("%w: directory is empty", ErrInvalidTarget)
	}

	clean := filepath.Clean(directory)
	if clean == "." || clean == string(filepath.Separator) {
		return "", fmt.Errorf("%w: %q is not a new child directory", ErrInvalidTarget, directory)
	}

	abs, err := filepath.Abs(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidTarget, directory, err)
	}
	// 卷根没有可独占创建的子目录名。
	if filepath.Dir(abs) == abs {
		return "", fmt.Errorf("%w: %q is not a new child directory", ErrInvalidTarget, directory)
	}

	return abs, nil
}

// requireExistingDir 确认路径是已存在的普通目录，不接受符号链接。
func requireExistingDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("%w: parent %q: %w", ErrInvalidTarget, path, err)
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return fmt.Errorf("%w: parent %q must be a directory, not a link or file", ErrInvalidTarget, path)
	}

	return nil
}

// writeProject 在新建根内写入模板文件。
func writeProject(root *os.Root, manifestData []byte, plugin manifest.Manifest, example projectExample) error {
	if err := root.Mkdir("src", 0o755); err != nil {
		return fmt.Errorf("%w: create src directory: %w", ErrInvalidTarget, err)
	}

	metadata, err := json.MarshalIndent(market.ThirdPartyManifest{
		Format: manifest.Format, FormatVersion: 1, ID: plugin.ID, Name: plugin.Name,
		Category: plugin.Category, ReleaseAsset: "plugin.nspp", Platforms: []string{"windows"},
		Permissions: plugin.Capabilities,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: encode discovery metadata: %w", ErrInvalidOptions, err)
	}
	var capabilityFlag string
	if example.permission != "" {
		capabilityFlag = " -capability " + example.permission
	}
	var resourceFlag string
	if example.resourcePath != "" {
		resourceFlag = " -resource " + example.resourcePath
	}
	// 市场用 Markdown 围栏定位元数据，用户文本中的反引号不能提前结束或伪造围栏。
	readme := fmt.Sprintf(readmeFormat,
		strings.ReplaceAll(plugin.Name, "`", "&#96;"),
		plugin.HostAPIVersion,
		example.description,
		capabilityFlag,
		strings.ReplaceAll(string(metadata), "`", `\u0060`),
		resourceFlag,
	)

	// 使用 JSON 字符串字面量而不是 Go 的 strconv.Quote：JSON 转义同时是
	// JavaScript 兼容的，控制字符、引号、反斜杠与非 BMP 字符都能保持原值。
	nameLiteral, err := json.Marshal(plugin.Name)
	if err != nil {
		return fmt.Errorf("%w: encode plugin name: %w", ErrInvalidOptions, err)
	}
	var tsx string
	if example.permission == "" {
		tsx = fmt.Sprintf(example.source, nameLiteral)
	} else {
		tsx = fmt.Sprintf(exampleHeader, nameLiteral, example.description) + example.source
	}
	files := []struct {
		name string
		data []byte
	}{
		{manifest.Filename, manifestData},
		{"src/main.tsx", []byte(tsx)},
		{"tsconfig.json", []byte(tsconfigTemplate)},
		{"README.md", []byte(readme)},
		{".gitignore", []byte(gitignoreTemplate)},
		{".github/workflows/release.yml", []byte(fmt.Sprintf(ciWorkflowTemplate, capabilityFlag, resourceFlag))},
	}
	for _, file := range files {
		if err := writeExclusiveFile(root, file.name, file.data); err != nil {
			return err
		}
	}
	if example.resourcePath != "" {
		if err := writeExclusiveFile(root, example.resourcePath, []byte(example.resourceData)); err != nil {
			return err
		}
	}

	return nil
}

// writeExclusiveFile 在根内以独占方式写入普通文件，并在关闭前 Sync。
func writeExclusiveFile(root *os.Root, logical string, data []byte) error {
	local, err := filepath.Localize(logical)
	if err != nil {
		return fmt.Errorf("%w: %q: %w", ErrInvalidTarget, logical, err)
	}
	if !filepath.IsLocal(local) {
		return fmt.Errorf("%w: %q is not local", ErrInvalidTarget, logical)
	}
	// 嵌套文件（例如 .github/workflows）先创建父目录；根内 MkdirAll 不逃逸。
	if dir := filepath.Dir(local); dir != "." {
		if err := root.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("%w: create directory for %q: %w", ErrInvalidTarget, logical, err)
		}
	}

	file, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("%w: create %q: %w", ErrInvalidTarget, logical, err)
	}
	written, writeErr := file.Write(data)
	if writeErr == nil && written != len(data) {
		writeErr = io.ErrShortWrite
	}
	syncErr := file.Sync()
	closeErr := file.Close()

	return errors.Join(writeErr, syncErr, closeErr)
}

// removeCreatedDir 删除本次独占创建的项目目录。
func removeCreatedDir(dir string) error {
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("%w: remove %q: %w", ErrCleanup, dir, err)
	}

	return nil
}

// marshalManifest 生成带缩进的清单 JSON；解析仍由 manifest.Parse 负责。
func marshalManifest(m manifest.Manifest) ([]byte, error) {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(data, '\n'), nil
}

// fmtUnsupportedNSGo 统一报告不支持的编译器版本。
func fmtUnsupportedNSGo(version string) error {
	return fmt.Errorf("%w: got %q, want %q", ErrUnsupportedNSGo, version, SupportedNSGoVersion)
}

// fmtInvalidOptions 把清单结构错误归入创建参数类别，同时保留原始错误链。
func fmtInvalidOptions(err error) error {
	return fmt.Errorf("%w: %w", ErrInvalidOptions, err)
}
