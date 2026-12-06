//go:build nsgotest

package settings

// 原生正文测试也需链接 NSGo 根包，由其后端注册官方平台测试宿主。
// 仅在原生测试构建中导入，避免设置生产包依赖应用启动层。
import _ "github.com/nsgo-dev/nsgo"
