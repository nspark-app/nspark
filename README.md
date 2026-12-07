# NSpark

NSpark 是使用 Go 和 NSGo 原生界面的 Windows 桌面启动器。当前可搜索并打开开始菜单的 `.lnk` 应用快捷方式及一组 Windows 设置，可预览并登记本地 `.nspark` 插件包，在设置中管理启用状态，并静态搜索已启用插件；插件授权、内容匹配、加载和运行尚未接入。

## Windows 开发

当前工程基线为 Go 1.27.4 和 NSGo 0.5.0，以 `go.mod` / `go.sum` 为准；后续 NSGo API 和工具命令均按 0.5.0 核对。使用已安装的 NSGo CLI，先用 `nsgo version` 确认版本，在仓库根目录运行：

```powershell
nsgo dev -target native -host 127.0.0.1 ./cmd/nspark
```

NSGo 使用 `cmd/nspark/nsgo.yaml` 注入应用标识，启用重复启动的单实例转发。直接 `go build ./cmd/nspark` 适用于编译检查，但不会读取该配置。

当前按模块顺序在本地 `master` 分支推进；确需多分支并行时按模块使用 `feat/<module>`、`fix/<module>` 等名称，分别验证后整合。不将初始化分支长期用作开发主线，也不因此改动远端分支。

搜索支持名称、别名和离线拼音。输入 `设置`、`shezhi` 或 `shez`，可找到系统设置、远程设置、高级显示设置和 NSpark 设置。NSpark 设置也能从托盘打开，可选择跟随系统、浅色或深色主题，偏好保存在本机。

启动器使用带描边和阴影的图标网格，默认展示两行，可展开查看更多结果。←/→ 和 Tab/Shift+Tab 逐项循环，↑/↓ 在行间移动并尽量保列。按 Enter 或点击打开。Esc 先清空搜索，再隐藏面板；关闭面板也只隐藏，不退出。隐藏会清空查询，重新唤起时显示本次运行中成功打开过的最近使用。默认用 Alt+Space 唤起；如果快捷键被占用，托盘菜单会提示。

开始菜单应用先按名称参与搜索，再在后台补充从本机提取的实际应用图标。提取不了时使用随应用打包的 [nsgo-iconify](https://github.com/ayangweb/nsgo-iconify) 通用图标；系统设置也使用内置图标。拼音索引基于 [Unicode Unihan 主读音数据](internal/search/NOTICE)，不要求联网，不做短语多音字消歧。

## 本地插件安装预览与确认

打开 NSpark 设置的“插件”分组，通过右上角“更多 → 导入本地插件”选择一个 `.nspark` 包。宿主在后台检查包格式、兼容性及解包边界，展示名称、简介、ID、当前/待装版本、来源文件名和声明能力；点击“安装”只打开风险提示，明确确认后才提交安装登记。

- 当前只接受 NSGo **0.5.0**、`hostApiVersion=1` 且不声明能力的包。该 Host 标记仅用于内部安装登记兼容检查，不代表公开 Host API 或插件运行接口已经发布。
- 已安装且启用的记录会以名称、描述、关键词和插件 ID 静态出现在启动器搜索中；禁用记录不参与搜索。搜索结果只表示可发现，点击会提示插件运行尚未接入，不执行 bundle、不创建运行会话，也不授予能力。
- 安装记录位于 NSGo 应用数据目录下的 `plugins`。新安装保持未启用；更新保留旧启用状态、旧代码版本和现有数据。同版本不覆盖，预览后的事务冲突必须重新预览。
- 风险弹层的取消、遮罩和 Esc 只关闭弹层；返回搜索或关闭主面板只隐藏并保留当前预览，选择“结束运行”或退出应用才会取消相关工作并清理本次暂存。准备/提交限时 30 秒，预览闲置 10 分钟后取消；已越过提交点的操作按真实提交结果报告。
- 一次只保留一个安装预览，重复输入不替换或自动排队。源包不删除，来源只记录文件名；来源信息不证明发布者身份，路径检查也不是 OS 强隔离。
- 完成页只表示安装登记完成，不授予能力、不执行插件或辅助程序。提交后收尾失败与不确定状态会分别提示；需要恢复时停止继续安装，不猜测删除版本或事务证据。

已接线启动参数与 NSGo `OnOpenFiles` 的共同接收路径，但本轮不注册 Windows 文件关联。生产接收函数测试不等于初次启动、单实例文件转交或真实双击交付已经实测。

## 已安装插件详情与启用状态

设置“插件”列表项可进入右侧详情，从详情右上角“插件设置”下拉切换“启用插件”。层级与操作参考 ZTools：详情覆盖当前右侧内容，保留设置侧栏，复用同一主面板的宽度与位置，不新开设置窗口；不提供尚未接入的运行、卸载或数据管理操作。

- 详情展示名称、简介、ID、版本、来源、声明能力及已确认的启用状态。启用只影响搜索发现，不会执行入口或授予能力；点击搜索结果仍提示插件运行尚未接入。
- 状态动作复用安装器的唯一后台 worker；图线程只提交用户看到的完整记录和明确目标值，不打开文件。开关不乐观更新，后台确认后才同步详情、列表和搜索；忙碌或需要恢复时拒绝继续更改。
- 未提交失败或不确定结果保留原记录和最后一次有效搜索；已确认发布但收尾失败仍应用新状态，并提示重启检查，不把成功禁用误报为回滚或继续保留搜索入口。展示状态与有效搜索候选各自按 Revision 前进，后续忙碌或失败快照不会吞掉已确认的搜索更新，旧候选也不会覆盖新索引。
- Esc 先关闭下拉，再从详情返回插件列表，之后才返回搜索。宿主的返回或隐藏保留当前详情；“结束运行”才销毁正文。主题重绘和主面板重新挂载不会重置详情选择。

底层 `Store.SetEnabled` 仍是宿主内部合同，不是公开 Host API：

- 调用方必须提供明确读取的完整安装记录；与内存快照及磁盘 `current.json` 任一字段不一致都拒绝，不按 ID 或事务 ID 自动切换版本。只改变 `enabled`，保留版本、目录、事务、清单、来源和数据；事务 ID 不是状态修订号，不能识别完全相同记录的往返变化。
- 启用前复核实际清单、宿主兼容性、安全版本路径、非空普通入口（至多 128 MiB）和可选普通图标；不读取或执行入口正文，也不解码图标。禁用可在已打开的 Store 中绕过损坏版本内容，但记录、current、安装根与版本目录仍需合法。
- 同值请求完成对应复核后不写文件。替换报错按完整 current 判定未发布、已发布或不确定；发布后的取消或收尾错误不伪装成回滚。不确定或收尾失败会阻止继续写入，须显式恢复。
- 不复用会删除版本目录的安装回滚。只有本次确实独占创建的状态临时文件可由本次调用清理；残留证据不按名称或内容推断删除。`Recover`/重开仍完整复核 current 及实际版本，健康状态可重新加载，损坏证据须先修复；本轮不放宽恢复检查。

`Enabled` 只影响静态注册和内部读取门槛，不是能力授权、代码可信证明或生产运行许可。新安装仍默认未启用，更新仍保留已有状态。

## 已安装入口只读基础

`internal/plugin/install` 的 `Store.ReadBundle` 提供后续运行适配器使用的内部读取合同，不是插件运行入口，也未接入图形宿主：

- 只接受已提交且明确启用的记录，调用方必须提供固定事务 ID。读取前后比较磁盘 `current.json` 与内存中的完整安装记录；状态不一致时拒绝，不自动切换版本、启用插件或执行恢复。这不是对版本目录所有文件的完整性验证。
- 重新解析实际清单并检查宿主兼容性；通过安装根约束读取，逐段拒绝链接、Windows junction、其他重解析点和特殊文件。图标只检查文件，不解码。
- 清单和 bundle 的字节上限由调用方显式传入，分别不得超过 1 MiB 和 128 MiB 的工程上界；同时检查句柄大小和实际读取量。成功只返回固定版本记录的深复制及非空、有效 UTF-8 源码，句柄在返回前关闭。
- 不解析或执行 JavaScript，不创建 TSX 运行时、不授予能力、不改变安装或用户数据。启用状态与宿主支持能力都不代表用户授权；读取检查不证明代码可信，也不消除同一用户并发篡改或提供 OS 强隔离。

新安装仍保持未启用；用户可在设置详情中显式启用，但没有插件运行按钮。

## 已安装包内资源只读基础

`Store.ReadResource` 是宿主内部的磁盘读取合同，尚未接入 TSX、Host API 或图形入口：

- 与 `ReadBundle` 共用固定版本复核：只接受已安装、已启用且事务 ID 精确匹配的记录，读取前后比较完整 `current.json`，重新核对实际清单与兼容性。不自动启用、授权、恢复或切换版本；更新后使用旧事务的读取会失败。
- 路径是最多 1024 个 Unicode 字符的包内规范相对文件路径，拒绝穿越、绝对路径、URL、Windows 特殊路径和非规范写法，不做清理、URL 或百分号解码；`%`、`#` 仅作为文件名字面字符。文件名大小写沿用本地文件系统语义，不是按大小写隔离的权限白名单；本接口也不是公开资源 URI 协议，不应直接暴露给插件。
- 清单和资源字节上限由调用方显式提供，工程上界分别为 1 MiB 和 128 MiB。资源可为二进制或空文件；逐段拒绝链接、junction、其他重解析点及特殊文件，检查实际句柄和读取量，返回前关闭本次文件和版本目录句柄。
- 成功返回记录深复制、请求路径及独立字节；失败不返回部分内容。不解析、执行或解码资源，不返回文件句柄，不改变安装或用户数据；仍不消除同一用户 TOCTOU、硬链接及原地内容篡改，也不提供完整性认证或 OS 沙箱。

**该读取层不拦截 NSGo 的 `asset:`、媒体或 WebView。** NSGo 0.5.0 的 `Sandbox.Modules` 只能额外允许导入，不能删除默认导出；`WithFetcher` 仅覆盖 TSX fetch 的 HTTP(S) 路径。字体注册和 `console` 仍缺少公开的会话级撤销或过滤接口，因此生产运行阻断项仍保留。

## 内部原生运行会话基础

`internal/plugin/runtime` 新增仅供宿主内部使用的会话适配，**尚未接入正式应用入口**。它不是公开 SDK，也不代表已满足开放真实插件运行所需的安全边界：

- `New` 在图线程外调用 `Store.ReadBundle`，只接收固定事务、已启用、内部安装兼容标记 1、NSGo 0.5.0 且无声明能力的版本；构造阶段不执行代码。宿主绑定插件 ID、版本、事务及随机实例 ID，不从插件传参取得身份。
- `Mount` 在图线程绑定同一 tree 内的正文，一次会话只挂载一次；`tsx.Sandboxed` 使用显式非 nil 空 Capabilities/Grant、空 Host，并按插件 ID 设置存储分区、禁用 Storage。Secrets 依靠能力拒绝，不能把禁用 Storage 当成禁用 Secrets。该分区未开放存储操作，也不声称 NSGo 异步 KV 满足立即原子提交要求。
- `Close` 只发起关闭：取消会话、可跨 goroutine 中断 JS，再在图线程销毁正文；`Done` 才表示会话资源清理完成，不可在图线程同步等待它。加载或未处理的视图错误只关闭当前会话，并保留宿主正文。诊断错误只保存最多 4 KiB 的文本快照或标准 context 取消 sentinel，不保留脚本异常链；关闭时也释放生命周期 context。文本仍可能含插件自造内容，不直接展示或记录。
- 当前没有授权桥接、隐藏恢复期、分离、插件子窗口或包内资源加载协议。运行限制沿用 NSGo 0.5.0 默认工程数值，不代表性能验收结果；已启用和无能力声明都不等于用户授权或代码可信。

**开放生产运行前仍有阻断项：** NSGo 0.5.0 默认仍可导入 WebView，但来源与受限顶层导航有 Access 检查，不能混同为完全不受控；该检查不覆盖全部子资源。媒体 `asset:` 路径不受普通 capability 检查，不能证明只读取当前插件资源；字体注册及 `console` 还有宿主级副作用或原文日志。空能力并不等于完整的资源、网络或日志隔离。当前没有通过源码过滤、修改全局模块表或替换 NSGo 后端来绕过这些边界，也不自动启用或执行任何真实用户插件。

## 本地插件项目与打包

`nspark-dev create` 在不存在的新目录中创建最小原生 TSX 项目，包括 `manifest.json`、`src/main.tsx`、项目说明和项目自身的 `.gitignore`。默认插件版本为 `0.1.0`，不声明能力、不生成图标；已有目录即使为空也拒绝。

`nspark-dev pack` 使用 NSGo 0.5.0 的公开 `tsx/bundler.Compile` 编译源码，生成标准 ZIP `.nspark`，再调用正式包准备流程复核。它不执行源码、bundle 或辅助程序，不运行 npm/shell，不联网，也不需要签名密钥。

在仓库根目录运行，目标项目与输出的父目录必须已存在：

```powershell
go run ./cmd/nspark-dev create -id dev.example.minimal -name "示例插件" -host-api 1 -nsgo 0.5.0 .\minimal
go run ./cmd/nspark-dev pack -host-api 1 -nsgo 0.5.0 -output .\minimal.nspark .\minimal
go run ./cmd/nspark-dev check -host-api 1 -nsgo 0.5.0 .\minimal.nspark
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 .\minimal.nspark
```

- 创建与打包只支持当前 NSGo **0.5.0** 编译器；`-host-api` 与 `-nsgo` 显式提供，示例 Host API 值不是已发布接口的声明。
- 打包源入口默认 `src/main.tsx`，可用 `-source` 指定项目根内规范相对路径；清单 `entry` 是包中生成的 JS 文件名。不会把 bundle 写回源目录，只写入调用方指定的输出。
- 清单声明的图标自动包含；其他资源用重复的 `-resource <根内路径>` 显式包含，目录递归收集，同一文件只写入一次。不会默认打包整个源码树、`.git`、`.env` 或本地凭据；显式资源及源码引用仍需开发者检查。
- 读取、目录扫描和归档写入有开发限额；异常路径、链接、特殊文件、大小写冲突及已有输出会被拒绝。检查不是 OS 沙箱，不对抗同一用户并发篡改，也不承诺断电原子性。
- 成功信息在句柄和暂存释放后输出；若最终文件已生成但清理或终端输出失败，命令返回失败并报告副作用，不自动覆盖旧包。

这是本地项目创建、编译、校验与安装演练工具；图形宿主已接入上述预览与确认流程及已启用记录的静态搜索发现。`run`、能力授权、插件内容匹配、加载/运行、完整 SDK 和 CI 发布模板仍未完成。TSX 编译通过不等于原生插件 UI 运行通过。

## 本地插件包校验

`nspark-dev check` 校验本地 `.nspark` ZIP 的结构、解包限额、根 `manifest.json`、清单引用和兼容性。不要求签名或逐文件哈希；只写入独立暂存目录，不安装、不执行包内代码，也不联网。校验成功后会先清理暂存，再报告结果。

```powershell
go run ./cmd/nspark-dev check -host-api 1 -nsgo 0.5.0 .\example.nspark
```

`-host-api` 和 `-nsgo` 必填，当前与清单值精确匹配；上述值仅用于示例，不代表图形宿主已发布 Host API。能力支持集默认为空，可用重复的 `-capability <name>` 声明宿主支持哪些能力。这不授予插件权限。直接运行编译后的 `nspark-dev` 时，退出码 `0` 表示通过，`1` 表示校验、I/O 或清理失败，`2` 表示用法错误。

当前检查的是暂行格式，不验证插件代码的行为，也不解码图标；开发校验限额不是正式安装配额。

## 本地安装演练

`nspark-dev test-install` 在新建的临时安装根中演练首次版本提交、目录重新读取，以及可选的同一插件版本更新。它会保留旧版本、要求显式提供宿主兼容性参数，不授予能力、不执行插件或辅助程序、不联网，也不接触正式用户安装目录。只有临时 Store 关闭且文件清理成功后才报告通过。

```powershell
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 .\example.nspark
go run ./cmd/nspark-dev test-install -host-api 1 -nsgo 0.5.0 -update .\example-1.1.0.nspark .\example.nspark
```

本命令验证的是内部安装目录、版本指针和事务恢复基础，不能替代图形宿主的安装确认测试或静态搜索发现测试。能力授权、插件内容匹配、加载和运行尚未接入图形应用。Store 使用 Windows 进程锁和文件替换原语，但不提供数据迁移、OS 沙箱、跨资源原子事务或断电一致性保证。

## 测试

```powershell
go test ./...
go vet ./...
```

真实 TSX 编译、开发者 CLI 链路与 Windows 安装文件系统测试使用 `integration` 标签，下面这组命令不启动插件 UI：

```powershell
go test -mod=readonly -tags integration ./internal/plugin/project ./internal/plugin/install ./internal/plugin/installflow ./internal/app ./cmd/nspark-dev
go vet -mod=readonly -tags integration ./internal/plugin/project ./internal/plugin/install ./internal/plugin/installflow ./internal/app ./cmd/nspark-dev
```

`go test` 中的常规 UI 用例使用 `nsgotest` 无头运行。在 Windows 上使用已安装的 NSGo 0.5.0 CLI，顺序运行启动器、应用面板和设置正文测试，可验证原生输入、实时窗口尺寸、工作区边界和关闭行为：

```powershell
nsgo test -target windows ./internal/launcher
nsgo test -target windows -run 'TestNativeLauncher|TestNativeSettingsPanel|TestLauncherOpensHostSettings|TestLauncherSettingsEscape|TestPluginInstall|TestPluginSearch|TestPluginEnabled' ./internal/app
nsgo test -target windows ./internal/settings
```

官方 CLI 为每个顶层测试启动独立进程。应用面板测试的多个交互阶段共用同一个宿主，避免在同进程重复创建实际应用、让不同窗口线程共享 Windows 绘制设备。文件选择器 hook 用例只在无头模式运行，不替代系统文件选择器实测。

内部运行会话另有受控 TSX 测试，**会执行测试文件内自制的代码**，不读取或运行真实用户包。它们使用临时 Store，在无头模式验证合同，并可经官方 CLI 验证原生视图、错误、加载取消与关闭：

```powershell
go test -mod=readonly -tags integration ./internal/plugin/runtime
go vet -mod=readonly -tags integration ./internal/plugin/runtime
$previousGoFlags = $env:GOFLAGS
try {
    $env:GOFLAGS = "$previousGoFlags -mod=readonly -tags=integration".Trim()
    nsgo test -target windows -run '^TestSession' ./internal/plugin/runtime
} finally {
    $env:GOFLAGS = $previousGoFlags
}
```

如已有 `-tags`，应将 `integration` 合并到原标签中而不是用重复选项覆盖。该测试路径不是正式应用中的运行命令，也不证明 WebView、媒体资源或日志隔离已经完成。

原生计数模型断言与截图分别核对：曾观察到插件模型已更新而截图仍为旧帧；最近复跑中仅插件变化的截图已显示新值，但尚未定位先前差异的原因，不能据此宣称原生重绘问题已修复或全面验收。

真实失焦用例需要 Windows 允许测试窗口取得前台，不适用于仅能注入控件输入的环境。在可切换前台的桌面设置 `$env:NSPARK_TEST_FOREGROUND = '1'` 后，可单独运行 `TestNativeLauncherBlurClearsQuery`。全局快捷键、系统托盘、输入法和多屏缩放仍需实机核验。`demo/` 不参与正式应用构建和测试。
