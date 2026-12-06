# NSpark

NSpark 是使用 Go 和 NSGo 原生界面的 Windows 桌面启动器。当前可搜索并打开开始菜单的 `.lnk` 应用快捷方式及一组 Windows 设置；插件安装、搜索和运行尚未接入图形宿主。

## Windows 开发

当前工程基线为 Go 1.27.4 和 NSGo 0.5.0，以 `go.mod` / `go.sum` 为准；后续 NSGo API 和工具命令均按 0.5.0 核对。在仓库根目录运行：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.5.0 dev -target native -host 127.0.0.1 ./cmd/nspark
```

NSGo 使用 `cmd/nspark/nsgo.yaml` 注入应用标识，启用重复启动的单实例转发。直接 `go build ./cmd/nspark` 适用于编译检查，但不会读取该配置。

当前按模块顺序在本地 `master` 分支推进；确需多分支并行时按模块使用 `feat/<module>`、`fix/<module>` 等名称，分别验证后整合。不将初始化分支长期用作开发主线，也不因此改动远端分支。

搜索支持名称、别名和离线拼音。输入 `设置`、`shezhi` 或 `shez`，可找到系统设置、远程设置、高级显示设置和 NSpark 设置。NSpark 设置也能从托盘打开，可选择跟随系统、浅色或深色主题，偏好保存在本机。

启动器使用带描边和阴影的图标网格，默认展示两行，可展开查看更多结果。←/→ 和 Tab/Shift+Tab 逐项循环，↑/↓ 在行间移动并尽量保列。按 Enter 或点击打开。Esc 先清空搜索，再隐藏面板；关闭面板也只隐藏，不退出。隐藏会清空查询，重新唤起时显示本次运行中成功打开过的最近使用。默认用 Alt+Space 唤起；如果快捷键被占用，托盘菜单会提示。

开始菜单应用先按名称参与搜索，再在后台补充从本机提取的实际应用图标。提取不了时使用随应用打包的 [nsgo-iconify](https://github.com/ayangweb/nsgo-iconify) 通用图标；系统设置也使用内置图标。拼音索引基于 [Unicode Unihan 主读音数据](internal/search/NOTICE)，不要求联网，不做短语多音字消歧。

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

这是本地项目创建、编译、校验与安装演练工具；`run`、GUI 安装、授权、插件搜索/加载/运行、完整 SDK 和 CI 发布模板仍未完成。TSX 编译通过不等于原生插件 UI 运行通过。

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

本命令验证的是内部安装目录、版本指针和事务恢复基础；正式安装确认界面、能力授权、插件搜索、加载和运行尚未接入图形应用。Store 使用 Windows 进程锁和文件替换原语，但不提供数据迁移、OS 沙箱、跨资源原子事务或断电一致性保证。

## 测试

```powershell
go test ./...
go vet ./...
```

真实 TSX 编译、开发者 CLI 链路与 Windows 安装文件系统测试使用 `integration` 标签，不启动插件 UI：

```powershell
go test -mod=readonly -tags integration ./internal/plugin/project ./internal/plugin/install ./cmd/nspark-dev
go vet -mod=readonly -tags integration ./internal/plugin/project ./cmd/nspark-dev
```

`go test` 中的常规 UI 用例使用 `nsgotest` 无头运行。在 Windows 上，分开运行启动器交互测试和宿主窗口测试，可验证原生输入、窗口尺寸、工作区边界和关闭行为：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.5.0 test -target windows ./internal/launcher
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.5.0 test -target windows -run 'TestNativeLauncher|TestLauncherOpensHostSettings|TestAppSettings|TestApplySavedAppearance' ./internal/app
```

真实失焦用例需要 Windows 允许测试窗口取得前台，不适用于仅能注入控件输入的环境。在可切换前台的桌面设置 `$env:NSPARK_TEST_FOREGROUND = '1'` 后，可单独运行 `TestNativeLauncherBlurClearsQuery`。全局快捷键、系统托盘、输入法和多屏缩放仍需实机核验。`demo/` 不参与正式应用构建和测试。
