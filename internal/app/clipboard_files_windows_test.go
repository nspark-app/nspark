package app

import "testing"

// 只验证资源管理器使用的 URL 形式，不访问任何共享目录。
func TestClipboardSharedFileURL(test *testing.T) {
	const raw = "file://server/share/%E6%96%87%E6%A1%A3%20%231"
	if got, ok := fileURLPath(raw, true); !ok || got != `\\server\share\文档 #1` {
		test.Fatalf("共享路径 = %q, %v", got, ok)
	}
	if _, ok := fileURLPath(raw, false); ok {
		test.Fatal("安装包拖放接受了共享路径")
	}
	for _, invalid := range []string{"file://./pipe/name", "file://server/", "file://server:80/share", "file://server/C:/path"} {
		if _, ok := fileURLPath(invalid, true); ok {
			test.Fatalf("接受了无效共享路径 %q", invalid)
		}
	}
}
