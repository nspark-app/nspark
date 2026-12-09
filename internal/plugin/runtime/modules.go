package runtime

// 宿主向插件 bundle 提供的 NSGo UI 模块集合。
//
// tsx.SandboxModules 只列出沙箱允许导入的模块名，模块表还需要宿主程序实际导入
// 对应的注册包：github.com/nsgo-dev/nsgo/tsx/ui 在 init 中以 SandboxSafe 注册
// Button、Input、Switch 等 "nsgo/ui" 组件。缺少此导入时，插件的
// `import ... from "nsgo/ui"` 会在渲染时以 `no module "nsgo/ui"` 结束会话。
//
// 新增宿主模块时在此集中声明，并同步更新运行测试与插件文档，避免插件契约
// 与宿主实际注册的模块表脱节。
import (
	_ "github.com/nsgo-dev/nsgo/tsx/ui"

	_ "github.com/nspark-dev/nspark/internal/plugin/tsxicons"
)
