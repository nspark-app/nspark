package project

import (
	"fmt"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
)

// 示例只从内置列表选择，命令行文本不直接参与 TSX 或发布命令拼接。
type projectExample struct {
	permission   string
	description  string
	source       string
	resourcePath string
	resourceData string
}

func selectExample(name string) (projectExample, error) {
	switch name {
	case "", "minimal":
		return projectExample{description: "最小界面，不申请任何能力。", source: tsxFormat}, nil
	case "storage":
		return projectExample{
			permission: capability.Storage, description: "点击后读写插件自己的计数器，重新打开可继续累加。",
			source: `import { host } from "nsgo";
import type { PluginStorageGetItemResponse } from "nspark/storage";

async function run() {
  const key = "example.counter";
  const item = await host.call<PluginStorageGetItemResponse>("plugin.storage.getItem", { version: 1, key });
  const value = String((item.found ? Number(item.value) : 0) + 1);
  await host.call("plugin.storage.setItem", { version: 1, key, value });
  return "已保存计数 " + value;
}
` + exampleView("保存次数 +1", ""),
		}, nil
	case "resource":
		return projectExample{
			permission: capability.Resource, description: "读取随包打包的文本资源，并显示读取字节数。",
			resourcePath: "assets/example.txt", resourceData: "NSpark 包内资源示例。\n",
			source: `import { host } from "nsgo";
import type { ResourceReadResponse } from "nspark/resource";

async function run() {
  const resource = await host.call<ResourceReadResponse>("plugin.resource.read", {
    version: 1, path: "assets/example.txt",
  });
  return "已读取包内资源，共 " + resource.bytes + " 字节";
}
` + exampleView("读取包内资源", ""),
		}, nil
	case "file-read":
		return projectExample{
			permission: capability.FilesystemRead, description: "输入绝对路径，读取不超过 64 KiB 的测试文件，仅显示字节数。",
			source: `import { host } from "nsgo";
import { Input } from "nsgo/ui";
import type { FilesystemReadResponse } from "nspark/filesystem";

const path = signal("");
async function run() {
  if (!path().trim()) return "请先填写测试文件的绝对路径";
  const file = await host.call<FilesystemReadResponse>("filesystem.read", {
    version: 1, path: path().trim(), maxBytes: 64 * 1024,
  });
  return "读取完成，共 " + file.bytes + " 字节";
}
` + exampleView("读取测试文件", `      <Input accessibilityLabel="测试文件路径" placeholder="测试文件的绝对路径"
        value={path()} onChange={({ value }) => path.set(value)} />
`),
		}, nil
	case "file-write":
		return projectExample{
			permission: capability.FilesystemWrite, description: "输入已有测试目录的绝对路径，点击后写入带时间戳的文本文件。同名文件会被替换。",
			source: `import { host } from "nsgo";
import { Input } from "nsgo/ui";
import type { FilesystemWriteResponse } from "nspark/filesystem";

const directory = signal("");
async function run() {
  const folder = directory().trim();
  if (!folder) return "请先填写测试目录的绝对路径";
  const filename = "nspark-example-" + Date.now() + ".txt";
  const separator = folder.endsWith("/") || folder.endsWith("\\") ? "" : "\\";
  const result = await host.call<FilesystemWriteResponse>("filesystem.write", {
    version: 1, path: folder + separator + filename, encoding: "utf8", data: "NSpark 写入示例\n",
  });
  return "已写入 " + filename + "，共 " + result.bytes + " 字节";
}
` + exampleView("写入测试文件", `      <Input testID="example-directory" accessibilityLabel="测试目录" placeholder="测试目录的绝对路径"
        value={directory()} onChange={({ value }) => directory.set(value)} />
`),
		}, nil
	case "background":
		return projectExample{
			permission: capability.BackgroundRunning, description: "启动计时后隐藏内嵌页面，在恢复期内重新唤起，观察计时次数。授权不会延长恢复期。",
			source: `import { cleanup } from "nsgo";

function App() {
  const ticks = signal(0);
  const running = signal(false);
  let timer: ReturnType<typeof setInterval> | undefined;
  function stop() {
    if (timer !== undefined) clearInterval(timer);
    timer = undefined;
    running.set(false);
  }
  function toggle() {
    if (running()) return stop();
    timer = setInterval(() => ticks.set(ticks() + 1), 1000);
    running.set(true);
  }
  cleanup(stop);
  return (
    <View class="flex-1 gap-3 p-4">
      <Text class="text-[18px] font-semibold">{pluginName}</Text>
      <Text>{description}</Text>
      <Button testID="example-action" text={running() ? "停止计时" : "开始计时"} onPress={toggle} />
      <Text testID="example-status">{"计时次数 " + ticks()}</Text>
    </View>
  );
}

mount(App);
`,
		}, nil
	case "network":
		return projectExample{
			permission: capability.Network, description: "点击后请求 https://example.com/，只显示 HTTP 状态码。",
			source: `async function run() {
  const response = await fetch("https://example.com/");
  return "HTTP " + response.status;
}
` + exampleView("请求 example.com", ""),
		}, nil
	case "open-url":
		return projectExample{
			permission: capability.OpenURL, description: "点击后通过系统默认浏览器打开 https://example.com/。",
			source: `import { openUrl } from "nsgo";

async function run() {
  const opened = await openUrl("https://example.com/");
  return opened ? "已交给浏览器打开" : "未能打开链接";
}
` + exampleView("打开 example.com", ""),
		}, nil
	case "window":
		return projectExample{
			permission: capability.WindowCreateManage, description: "点击后打开并聚焦宿主管理的原生子窗口。",
			source: `import { host } from "nsgo";
import type { WindowCreateResponse } from "nspark/window";

export function Child() {
  return <View class="p-4"><Text>关闭此窗口可返回插件。</Text></View>;
}

async function run() {
  const child = await host.call<WindowCreateResponse>("window.create", {
    version: 1, export: "Child", title: "示例子窗口",
  });
  await host.call("window.manage", { version: 1, windowId: child.windowId, operation: "focus" });
  return "已创建子窗口";
}
` + exampleView("打开子窗口", ""),
		}, nil
	default:
		return projectExample{}, fmt.Errorf("%w: 未知的 -example 示例 %q，请查看 create -h", ErrInvalidOptions, name)
	}
}

func exampleView(label, controls string) string {
	return `
function App() {
  const busy = signal(false);
  const status = signal("请在安装并授权后试用");
  async function onPress() {
    if (busy()) return;
    busy.set(true);
    status.set("处理中…");
    try {
      status.set(await run());
    } catch {
      status.set("操作失败，请检查插件权限和运行环境");
    } finally {
      busy.set(false);
    }
  }
  return (
    <View class="flex-1 gap-3 p-4">
      <Text class="text-[18px] font-semibold">{pluginName}</Text>
      <Text>{description}</Text>
` + controls + `      <Button testID="example-action" text="` + label + `" disabled={busy()} onPress={onPress} />
      <Text testID="example-status">{status()}</Text>
    </View>
  );
}

mount(App);
`
}

const exampleHeader = `import { mount, signal, Text, View } from "nsgo";
import { Button } from "nsgo/ui";

const pluginName = %s;
const description = %q;

`
