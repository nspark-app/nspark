//go:build windows && integration

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// 仅在显式指定可信示例源码时执行。临时安装记录只开放本场景所需的能力。
func playgroundSession(test *testing.T, permissions ...string) *Session {
	test.Helper()
	project := os.Getenv("NSPARK_EXAMPLE_PROJECT")
	if project == "" {
		test.Skip("需用 NSPARK_EXAMPLE_PROJECT 指定本地插件测试台源码目录")
	}
	source, err := bundler.Compile(os.DirFS(project), "src/main.tsx")
	if err != nil {
		test.Fatal(err)
	}
	store, record, _ := sessionFixture(test, source, func(record *catalog.Record) {
		record.Manifest.Capabilities = permissions
	})
	return newFixtureSession(test, test.Context(), store, record)
}

func TestPlaygroundWindowLifecycle(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生子窗口")
	}
	session := playgroundSession(test, capability.WindowCreateManage)
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		desktop.OpenWindow(scope, desktop.WindowOptions{Title: "测试台主窗口", Width: 800, Height: 620}, func(view *core.Scope) core.Node {
			node, err := session.Mount(view)
			if err != nil {
				panic(err)
			}
			return node
		})
	})
	main := app.Surface("title:测试台主窗口")
	main.WaitFor("id:title-search-card", 5*time.Second)
	main.ScrollIntoView("id:window-card")
	press := func(button, expected string) {
		test.Helper()
		main.Press("id:" + button + "-plugin-window")
		main.WaitUntil(5*time.Second, func() bool {
			return strings.HasPrefix(main.Find("id:window-status").Text, expected)
		})
	}
	create := func() *nsgotest.Surface {
		test.Helper()
		press("create", "已请求聚焦子窗口")
		child := app.Surface("title:NSpark 示例子窗口")
		child.WaitFor("id:example-child-count", 5*time.Second)
		if child.Find("id:example-child-count").Text != "子窗口计数：0" {
			test.Fatal("新建子窗口继承了旧窗口计数")
		}
		return child
	}
	child := create()
	child.Press("id:example-child-add")
	press("hide", "已请求隐藏子窗口")
	app.WaitUntil(3*time.Second, func() bool { return !child.WindowState().Visible })
	press("show", "已请求显示子窗口")
	app.WaitUntil(3*time.Second, func() bool { return child.WindowState().Visible })
	press("create", "已请求聚焦子窗口")
	if child.Find("id:example-child-count").Text != "子窗口计数：1" || session.windows.registry.Count() != 1 {
		test.Fatal("隐藏、显示或聚焦操作重建了子窗口")
	}
	press("close", "子窗口已关闭")
	child = create()
	child.Close()
	app.WaitUntil(3*time.Second, func() bool { return session.windows.registry.Count() == 0 })
	press("create", "子窗口已不存在")
	create()
	press("hide", "已请求隐藏子窗口")
	session.Close()
	app.WaitUntil(3*time.Second, func() bool { return sessionDone(session) && len(app.Surfaces()) == 1 })
}

func playgroundFiles(test *testing.T, permissions ...string) (*nsgotest.App, string) {
	test.Helper()
	session := playgroundSession(test, permissions...)
	app := nsgotest.Start(test, func(view *core.Scope) core.Node {
		node, err := session.Mount(view)
		if err != nil {
			panic(err)
		}
		return node
	}, nsgotest.Size(800, 620))
	app.WaitFor("id:title-search-card", 5*time.Second)
	app.ScrollIntoView("id:filesystem-card")
	app.Press("id:filesystem-temp")
	app.WaitUntil(5*time.Second, func() bool {
		return strings.HasPrefix(app.FindMounted("id:filesystem-status").Text, "已填入临时路径")
	})
	directory, err := session.storage.store.TemporaryDirectory(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	if files, err := os.ReadDir(directory); err != nil || len(files) != 0 {
		test.Fatalf("填入路径时不应写入文件：%v，%v", files, err)
	}
	return app, directory
}

func TestPlaygroundFilePreview(test *testing.T) {
	app, directory := playgroundFiles(test, capability.Storage, capability.FilesystemRead, capability.FilesystemWrite)
	app.Press("id:filesystem-write")
	app.WaitUntil(5*time.Second, func() bool {
		return strings.HasPrefix(app.FindMounted("id:filesystem-status").Text, "写入完成")
	})
	files, err := os.ReadDir(directory)
	if err != nil || len(files) != 1 || !strings.HasPrefix(files[0].Name(), "playground-") {
		test.Fatalf("临时文件不符合预期：%v，%v", files, err)
	}
	path := filepath.Join(directory, files[0].Name())
	const initial = "NSpark 文件读写 Host API 测试"
	if data, err := os.ReadFile(path); err != nil || string(data) != initial {
		test.Fatalf("实际写入内容为 %q，错误 %v", data, err)
	}
	read := func(expected string) {
		test.Helper()
		app.Press("id:filesystem-read")
		app.WaitUntil(5*time.Second, func() bool {
			return app.FindMounted("id:filesystem-read-result").Text == expected
		})
	}
	read("UTF-8 内容预览：" + initial)
	prefix := strings.Repeat("文", 255) + "🌟"
	if err := os.WriteFile(path, []byte(prefix+"尾"), 0o600); err != nil {
		test.Fatal(err)
	}
	read("UTF-8 内容预览：" + prefix + "…")
	if err := os.WriteFile(path, []byte{0, 1, 255, 254}, 0o600); err != nil {
		test.Fatal(err)
	}
	read("非 UTF-8 文件，Base64 预览：AAH//g==")
	if err := os.WriteFile(path, make([]byte, (64<<10)+1), 0o600); err != nil {
		test.Fatal(err)
	}
	app.Press("id:filesystem-read")
	app.WaitUntil(5*time.Second, func() bool {
		return strings.HasPrefix(app.FindMounted("id:filesystem-status").Text, "读取失败")
	})
	if app.FindMounted("id:filesystem-read-result").Text != "" {
		test.Fatal("文件超限后仍显示上次读取的内容")
	}
}

func TestPlaygroundStorageDoesNotGrantFileAccess(test *testing.T) {
	app, directory := playgroundFiles(test, capability.Storage)
	app.Press("id:filesystem-write")
	app.WaitUntil(5*time.Second, func() bool {
		return strings.HasPrefix(app.FindMounted("id:filesystem-status").Text, "写入失败")
	})
	if files, err := os.ReadDir(directory); err != nil || len(files) != 0 {
		test.Fatalf("未授权的写入改变了临时目录：%v，%v", files, err)
	}
}
