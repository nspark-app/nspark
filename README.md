# NSpark

NSpark 是使用 Go 和 NSGo 原生界面的 Windows 桌面启动器。当前可搜索并打开开始菜单的 `.lnk` 应用快捷方式及一组 Windows 设置；插件安装、搜索和运行尚未接入。

## Windows 开发

需要 Go 1.27.3 或更新版本。在仓库根目录运行：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.4.0 dev -target native -host 127.0.0.1 ./cmd/nspark
```

NSGo 使用 `cmd/nspark/nsgo.yaml` 注入应用标识，启用重复启动的单实例转发。直接 `go build ./cmd/nspark` 适用于编译检查，但不会读取该配置。

输入应用名称或设置名称（例如 `蓝牙`）；用 ↑/↓ 或 Tab/Shift+Tab 循环选择，按 Enter 或点击打开。Esc 先清空搜索，再隐藏启动器；关闭窗口也只隐藏，不退出。默认用 Alt+Space 唤起，也可从托盘打开或退出；如果快捷键被占用，托盘菜单会提示。

## 测试

```powershell
go test ./...
go vet ./...
```

`go test` 中的 UI 用例使用 `nsgotest` 无头运行。在 Windows 上可用同一组启动器用例测试原生输入与窗口渲染：

```powershell
go run github.com/nsgo-dev/nsgo/cmd/nsgo@v0.4.0 test -target windows ./internal/launcher
```

全局快捷键、系统托盘、输入法和多屏缩放仍需在真实桌面单独核验。`demo/` 不参与正式应用构建和测试。
