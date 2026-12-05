# NSpark

NSpark 是使用 Go 和 NSGo 原生界面的 Windows 桌面启动器。当前可搜索并打开开始菜单的 `.lnk` 应用快捷方式及一组 Windows 设置；插件安装、搜索和运行尚未接入。

## Windows 开发

需要 Go 1.27.3 或更新版本。在仓库根目录运行：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.4.0 dev -target native -host 127.0.0.1 ./cmd/nspark
```

NSGo 使用 `cmd/nspark/nsgo.yaml` 注入应用标识，启用重复启动的单实例转发。直接 `go build ./cmd/nspark` 适用于编译检查，但不会读取该配置。

搜索支持名称、别名和离线拼音。输入 `设置`、`shezhi` 或 `shez`，可找到系统设置、远程设置、高级显示设置和 NSpark 设置。NSpark 设置也能从托盘打开，可选择跟随系统、浅色或深色主题，偏好保存在本机。

启动器使用带描边和阴影的图标网格，默认展示两行，可展开查看更多结果。←/→ 和 Tab/Shift+Tab 逐项循环，↑/↓ 在行间移动并尽量保列。按 Enter 或点击打开。Esc 先清空搜索，再隐藏面板；关闭面板也只隐藏，不退出。隐藏会清空查询，重新唤起时显示本次运行中成功打开过的最近使用。默认用 Alt+Space 唤起；如果快捷键被占用，托盘菜单会提示。

开始菜单应用先按名称参与搜索，再在后台补充从本机提取的实际应用图标。提取不了时使用随应用打包的 [nsgo-iconify](https://github.com/ayangweb/nsgo-iconify) 通用图标；系统设置也使用内置图标。拼音索引基于 [Unicode Unihan 主读音数据](internal/search/NOTICE)，不要求联网，不做短语多音字消歧。

## 本地插件包校验

`nspark-dev check` 校验本地 `.nspark` ZIP 的结构、解包限额、根 `manifest.json`、清单引用和兼容性。不要求签名或逐文件哈希；只写入独立暂存目录，不安装、不执行包内代码，也不联网。校验成功后会先清理暂存，再报告结果。

```powershell
go run ./cmd/nspark-dev check -host-api 1 -nsgo 0.4.0 .\example.nspark
```

`-host-api` 和 `-nsgo` 必填，当前与清单值精确匹配；上述值仅用于示例，不代表图形宿主已发布 Host API。能力支持集默认为空，可用重复的 `-capability <name>` 声明宿主支持哪些能力。这不授予插件权限。直接运行编译后的 `nspark-dev` 时，退出码 `0` 表示通过，`1` 表示校验、I/O 或清理失败，`2` 表示用法错误。

当前检查的是暂行格式，不验证插件代码的行为，也不解码图标。安装确认、版本提交与插件运行尚未接入；开发校验限额不是正式安装配额。

## 测试

```powershell
go test ./...
go vet ./...
```

`go test` 中的常规 UI 用例使用 `nsgotest` 无头运行。在 Windows 上，分开运行启动器交互测试和宿主窗口测试，可验证原生输入、窗口尺寸、工作区边界和关闭行为：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.4.0 test -target windows ./internal/launcher
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.4.0 test -target windows -run 'TestNativeLauncher|TestLauncherOpensHostSettings|TestAppSettings|TestApplySavedAppearance' ./internal/app
```

真实失焦用例需要 Windows 允许测试窗口取得前台，不适用于仅能注入控件输入的环境。在可切换前台的桌面设置 `$env:NSPARK_TEST_FOREGROUND = '1'` 后，可单独运行 `TestNativeLauncherBlurClearsQuery`。全局快捷键、系统托盘、输入法和多屏缩放仍需实机核验。`demo/` 不参与正式应用构建和测试。
