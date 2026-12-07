//go:build integration && nsgotest

package runtime

import (
	"testing"

	// 官方平台测试宿主由 NSGo 根包注册；生产 runtime 包不依赖应用启动层。
	_ "github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// 原生测试由官方 runner 持有平台主线程，不另建桌面后端。
func TestMain(m *testing.M) { nsgotest.Main(m) }
