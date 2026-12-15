package settings

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestPluginSettingsButtonStatesStayReadable 约束所有按钮状态只改变颜色，
// 不以整个控件的 Opacity 淡化文字；危险悬停/按下保持实色和更高文字对比。
func TestPluginSettingsButtonStatesStayReadable(t *testing.T) {
	t.Parallel()
	for _, theme := range []struct {
		name string
		dark bool
	}{
		{name: "浅色"},
		{name: "深色", dark: true},
	} {
		t.Run(theme.name, func(t *testing.T) {
			colors := settingsColorsFor(theme.dark)
			for _, button := range []struct {
				name  string
				style core.Style
			}{
				{name: "普通", style: pluginSettingsSecondaryButtonStyle(colors)},
				{name: "主要", style: pluginSettingsPrimaryButtonStyle(colors)},
				{name: "危险", style: pluginSettingsDangerButtonStyle(colors)},
			} {
				t.Run(button.name, func(t *testing.T) {
					for _, state := range []*core.Style{
						&button.style, button.style.Hover, button.style.Pressed, button.style.FocusVisible, button.style.Disabled,
					} {
						if state != nil && state.Opacity.Value() != 1 {
							t.Fatal("按钮状态设置了整控件透明度，文字或焦点会被同时淡化")
						}
					}
					if focus := button.style.FocusVisible; focus == nil || focus.OutlineWidth < 2 {
						t.Fatal("按钮缺少可读的键盘焦点描边")
					}
				})
			}
			danger := pluginSettingsDangerButtonStyle(colors)
			for _, state := range []core.Style{danger, *danger.Hover, *danger.Pressed} {
				_, _, _, alpha := state.Background.Components()
				if alpha != 1 {
					t.Fatal("危险确认底色不是实色，文字对比会随底层内容改变")
				}
			}
		})
	}
}

// TestPluginPreviewSameVersion 校验同版判断只依赖预览快照，不读写 Store。
func TestPluginPreviewSameVersion(t *testing.T) {
	cases := []struct {
		name      string
		current   string
		incoming  string
		hasCurren bool
		want      bool
	}{
		{name: "首次安装", incoming: "1.0.0", want: false},
		{name: "版本文本相同", current: "1.0.0", incoming: "1.0.0", hasCurren: true, want: true},
		{name: "构建元数据不同仍视为同版", current: "1.0.0+build.1", incoming: "1.0.0+build.2", hasCurren: true, want: true},
		{name: "补丁版本不同", current: "1.0.0", incoming: "1.0.1", hasCurren: true, want: false},
		{name: "预发布版本不同", current: "1.0.0-rc.1", incoming: "1.0.0", hasCurren: true, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			preview := install.Preview{
				Manifest: manifest.Manifest{Version: tc.incoming},
			}
			if tc.hasCurren {
				preview.Current = &catalog.Record{
					Manifest: manifest.Manifest{Version: tc.current},
				}
			}

			if got := pluginPreviewSameVersion(preview); got != tc.want {
				t.Fatalf("pluginPreviewSameVersion() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestPluginPreviewCapabilitiesLabel 确认空能力只显示“未声明能力”。
func TestPluginPreviewCapabilitiesLabel(t *testing.T) {
	cases := []struct {
		name         string
		capabilities []string
		want         string
	}{
		{name: "未声明", want: "未声明能力"},
		{name: "空字符串忽略", capabilities: []string{"", "  "}, want: "未声明能力"},
		{name: "单个能力", capabilities: []string{"clipboard.read"}, want: "读取剪贴板"},
		{name: "后台运行", capabilities: []string{capability.BackgroundRunning}, want: "隐藏期间后台运行"},
		{name: "多个能力", capabilities: []string{"clipboard.read", "file.write"}, want: "读取剪贴板、file.write"},
		{name: "已知能力使用中文名称", capabilities: []string{
			capability.Storage, capability.Network, capability.OpenURL,
			capability.FilesystemRead, capability.FilesystemWrite,
		}, want: "持久化存储、访问网络、打开系统链接、读取文件、写入文件"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pluginPreviewCapabilitiesLabel(tc.capabilities); got != tc.want {
				t.Fatalf("pluginPreviewCapabilitiesLabel() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

func TestPluginCapabilityNoticeForClipboard(t *testing.T) {
	for _, name := range []string{"clipboard.read", "clipboard.write"} {
		t.Run(name, func(t *testing.T) {
			notice := pluginCapabilityNotice([]string{name})
			if !strings.Contains(notice, "同时声明并授权读取和写入") {
				t.Fatalf("pluginCapabilityNotice(%q) = %q", name, notice)
			}
		})
	}
	if got := pluginCapabilityNotice(nil); got != "" {
		t.Fatalf("pluginCapabilityNotice(nil) = %q, want empty", got)
	}
}

// TestPluginAddedCapabilities 确认只在更新时列出待装版本新增的能力。
func TestPluginAddedCapabilities(t *testing.T) {
	cases := []struct {
		name    string
		current []string
		next    []string
		want    []string
	}{
		{name: "无新增", current: []string{"clipboard.read"}, next: []string{"clipboard.read"}},
		{name: "新增一项", current: []string{"clipboard.read"}, next: []string{"clipboard.read", "network"}, want: []string{"network"}},
		{name: "移除不算新增", current: []string{"clipboard.read", "network"}, next: []string{"clipboard.read"}},
		{name: "忽略空白与重复", current: nil, next: []string{" network", "", "network", "network "}, want: []string{"network"}},
		{name: "首次安装全部算新增", current: nil, next: []string{"clipboard.read"}, want: []string{"clipboard.read"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := pluginAddedCapabilities(tc.current, tc.next)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pluginAddedCapabilities() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestPluginRemovedCapabilities 确认更新预览不会隐藏被新版清单移除的能力。
func TestPluginRemovedCapabilities(t *testing.T) {
	cases := []struct {
		name    string
		current []string
		next    []string
		want    []string
	}{
		{name: "无移除", current: []string{"clipboard.read"}, next: []string{"clipboard.read"}},
		{name: "移除一项", current: []string{"clipboard.read", "network"}, next: []string{"clipboard.read"}, want: []string{"network"}},
		{name: "忽略空白与重复", current: []string{" network", "network", "clipboard.read"}, next: []string{"clipboard.read"}, want: []string{"network"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := pluginRemovedCapabilities(tc.current, tc.next)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pluginRemovedCapabilities() = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// TestPluginPreviewInfoShowsRemovedCapabilitiesAndSchema 验证更新详情披露权限和数据版本变化。
func TestPluginPreviewInfoShowsRemovedCapabilitiesAndSchema(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return pluginPreviewInfoCard(settingsColorsFor(false), install.Preview{
			Manifest: manifest.Manifest{
				ID: "dev.example.update", Version: "2.0.0", DataSchemaVersion: 3,
				Capabilities: []string{"clipboard.read"},
			},
			Current: &catalog.Record{Manifest: manifest.Manifest{
				ID: "dev.example.update", Version: "1.0.0", DataSchemaVersion: 2,
				Capabilities: []string{"clipboard.read", "network"},
			}},
		})
	}, testDesktopEnvironment())

	if got := app.Find("id:plugin-preview-removed-capabilities").Text; got != "访问网络" {
		t.Fatalf("移除能力 = %q", got)
	}
	if got := app.Find("id:plugin-preview-data-schema").Text; got != "2 → 3" {
		t.Fatalf("数据版本 = %q", got)
	}
}

// TestPluginPreviewInfoShowsAddedCapabilities 验证更新预览同时展示当前能力与新增能力。
func TestPluginPreviewInfoShowsAddedCapabilities(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return pluginPreviewInfoCard(settingsColorsFor(false), install.Preview{
			Manifest: manifest.Manifest{
				ID: "dev.example.update", Version: "2.0.0",
				Capabilities: []string{"clipboard.read", "network"},
			},
			Current: &catalog.Record{Manifest: manifest.Manifest{
				ID: "dev.example.update", Version: "1.0.0",
				Capabilities: []string{"clipboard.read"},
			}},
		})
	}, testDesktopEnvironment())

	if got := app.Find("id:plugin-preview-current-version").Text; got != "1.0.0" {
		t.Fatalf("当前版本 = %q", got)
	}
	if got := app.Find("id:plugin-preview-current-capabilities").Text; got != "读取剪贴板" {
		t.Fatalf("当前能力 = %q", got)
	}
	if got := app.Find("id:plugin-preview-added-capabilities").Text; got != "访问网络" {
		t.Fatalf("新增能力 = %q", got)
	}
	if notice := app.Find("id:plugin-preview-capability-notice").Text; !strings.Contains(notice, "不代理网络请求") ||
		strings.Contains(notice, "文件权限") || strings.Contains(notice, "辅助程序") {
		t.Fatalf("网络声明披露错误：%q", notice)
	}
}

func TestPluginPreviewUpdateRisk(test *testing.T) {
	preview := install.Preview{
		Manifest: manifest.Manifest{
			ID: "dev.example.update", Name: "示例插件", Version: "2.0.0",
			Capabilities:      []string{capability.Storage, capability.FilesystemWrite},
			DataSchemaVersion: 2, DataMigrationEntry: "migrate",
		},
		Source:        catalog.Source{Kind: catalog.SourceThirdParty, Name: "community/example"},
		SourceChanged: true,
		Current: &catalog.Record{
			Manifest: manifest.Manifest{ID: "dev.example.update", Version: "1.0.0", DataSchemaVersion: 1,
				Capabilities: []string{capability.Storage}},
			Source: catalog.Source{Kind: catalog.SourceOfficial, Name: "nspark-app/plugins"},
		},
	}
	app := nsgotest.StartApp(test, func(scope *core.Scope) {
		openSettingsTestContent(test, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionPlugins),
			Plugins: InstallViewOptions{State: func() installflow.State {
				return installflow.State{Phase: installflow.Previewing, Preview: &preview}
			}},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(test, app)
	surface.Press("id:plugin-risk-open")
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	summary := surface.Find("id:plugin-risk-summary").Text
	for _, want := range []string{"1.0.0 → 2.0.0", "来源已变更", "官方目录 · nspark-app/plugins", "第三方 · 未验证 · community/example",
		"新增能力：写入文件", "新增敏感能力将在插件首次调用时重新确认", "不限于手动选择的文件", "保持禁用", "运行新版插件的迁移入口", "发布者身份未经验证"} {
		if !strings.Contains(summary, want) {
			test.Errorf("确认摘要缺少 %q：%s", want, summary)
		}
	}
	if strings.Contains(summary, "默认启用") || strings.Contains(summary, "本地插件包") || strings.Contains(summary, "持久化存储") {
		test.Fatalf("错误标注更新来源、状态或新增能力：%s", summary)
	}
}

func TestPluginPreviewMigrationGate(test *testing.T) {
	for _, scenario := range []struct {
		name    string
		schema  uint32
		blocked bool
		want    string
	}{
		{"数据版本倒退", 0, true, "低于当前版本"},
		{"无需迁移", 1, false, "保持启用"},
		{"缺少迁移入口", 2, true, "未声明可用的迁移入口"},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			preview := install.Preview{
				Manifest: manifest.Manifest{Version: "2.0.0", DataSchemaVersion: scenario.schema},
				Current:  &catalog.Record{Enabled: true, Manifest: manifest.Manifest{Version: "1.0.0", DataSchemaVersion: 1}},
			}
			app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
				return pluginPreviewBody(scope, InstallViewOptions{}, settingsColorsFor(false), installflow.State{Preview: &preview}, core.NewSignal(scope, false))
			}, testDesktopEnvironment())
			if app.Enabled("id:plugin-risk-open") == scenario.blocked ||
				!strings.Contains(app.Find("id:plugin-preview-effect").Text, scenario.want) {
				test.Fatalf("迁移预览与提交条件不符：%v", app.Texts())
			}
		})
	}
}

// TestPluginPreviewSourceLabel 确认来源只显示安全标识，不暴露路径或 URL。
func TestPluginPreviewSourceLabel(t *testing.T) {
	cases := []struct {
		name   string
		source catalog.Source
		want   string
	}{
		{name: "缺失来源", want: "本地文件"},
		{name: "本地包", source: catalog.Source{Kind: catalog.SourceLocal, Name: "demo.nspp"}, want: "本地文件 · demo.nspp"},
		{name: "官方仓库", source: catalog.Source{Kind: catalog.SourceOfficial, Name: "nspark-app/plugins"}, want: "官方目录 · nspark-app/plugins"},
		{name: "第三方仓库", source: catalog.Source{Kind: catalog.SourceThirdParty, Name: "community/example"}, want: "第三方 · 未验证 · community/example"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pluginPreviewSourceLabel(tc.source); got != tc.want {
				t.Fatalf("pluginPreviewSourceLabel() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestPluginPreviewInitial 确认缺图标时使用中性文字标记。
func TestPluginPreviewInitial(t *testing.T) {
	cases := []struct {
		name  string
		title string
		id    string
		want  string
	}{
		{name: "中文名称首字", title: "截图助手", id: "example.screenshot", want: "截"},
		{name: "无名称退回 ID", id: "example.local", want: "e"},
		{name: "全空", want: "?"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			preview := install.Preview{Manifest: manifest.Manifest{Name: tc.title, ID: tc.id}}
			if got := pluginPreviewInitial(preview); got != tc.want {
				t.Fatalf("pluginPreviewInitial() = %q，期望 %q", got, tc.want)
			}
		})
	}
}

// TestPluginSettingsUnavailableWithoutOptions 确认无注入时插件分组明确不可用，
// 不出现导入入口。
func TestPluginSettingsUnavailableWithoutOptions(t *testing.T) {
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		openSettingsTestContent(t, scope, Content(scope))
	}, testDesktopEnvironment())

	surface := settingsTestSurface(t, app)
	surface.Press("id:app-settings-nav-plugins")
	surface.WaitFor("id:plugin-status", time.Second)
	surface.Find("id:plugin-status >> text:" + installflow.MessageInstallConfig)
	if got := surface.Find("id:plugin-unavailable-hint").Text; got != pluginSettingsUnavailableHint(installflow.MessageInstallConfig) {
		t.Fatalf("未配置依赖应展示配置说明：%q", got)
	}
	if surface.Exists("id:plugin-import-more") {
		t.Fatal("本地安装不可用时不应出现导入菜单")
	}
	if surface.Exists("id:plugin-list") {
		t.Fatal("本地安装不可用时不应出现安装列表")
	}
}

// TestPluginSettingsUnavailableHints 固定分类建议，未知原因不得被推断为恢复失败。
func TestPluginSettingsUnavailableHints(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		message string
		want    string
	}{
		{message: installflow.MessageInstallConfig, want: "未配置完整"},
		{message: installflow.MessageInstallPlatform, want: "受支持的 Windows"},
		{message: installflow.MessageInstallDirectory, want: "读写权限"},
		{message: installflow.MessageInstallLocked, want: "不要手动删除锁文件"},
		{message: installflow.MessageInstallClosed, want: "重新启动"},
		{message: installflow.MessageInstallRecovery, want: "不是重新选择插件包"},
		{message: installflow.MessageInstallMetadata, want: "没有自动修复入口"},
		{message: installflow.MessageUnavailable, want: "尚未确定具体原因"},
		{message: `D:\private\plugins`, want: "尚未确定具体原因"},
	} {
		if got := pluginSettingsUnavailableHint(tc.message); !strings.Contains(got, tc.want) || strings.Contains(got, "private") {
			t.Errorf("hint(%q) = %q, want fixed guidance containing %q", tc.message, got, tc.want)
		}
	}
}

// TestPluginSettingsImportAfterConflictOrRecovery 区分可重新预览的冲突与不可继续导入的恢复失败。
func TestPluginSettingsImportAfterConflictOrRecovery(t *testing.T) {
	var state *core.Signal[*installflow.State]
	imports := 0
	// 原生 CLI 只隔离顶层测试；在同一 App 中发布快照，避免重复创建窗口线程与绘制设备。
	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		state = core.NewSignal(scope, &installflow.State{Phase: installflow.Idle})
		openSettingsTestContent(t, scope, Content(scope, Options{
			Section: core.NewSignal(scope, SectionPlugins),
			Plugins: InstallViewOptions{
				State:  func() installflow.State { return state.Get().Clone() },
				Import: func(*core.Scope, func()) { imports++ },
				Drop:   func(*core.Scope, []string, func()) { imports++ },
			},
		}))
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	for _, tc := range []struct {
		name    string
		state   installflow.State
		allowed bool
	}{
		{name: "普通预览冲突", state: installflow.State{Phase: installflow.Idle, Error: true, Message: installflow.MessageConflict}, allowed: true},
		{name: "安装根恢复失败", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallRecovery}},
		{name: "目录占用", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallLocked}},
		{name: "目录无效", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallDirectory}},
		{name: "安装记录无效", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallMetadata}},
		{name: "未配置", state: installflow.State{Phase: installflow.Unavailable, Message: installflow.MessageInstallConfig}},
		{name: "不支持平台", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallPlatform}},
		{name: "已关闭", state: installflow.State{Phase: installflow.Unavailable, Error: true, Message: installflow.MessageInstallClosed}},
		{name: "恢复后可重新导入", state: installflow.State{Phase: installflow.Idle, Message: installflow.MessageCanceled}, allowed: true},
	} {
		t.Logf("阶段：%s", tc.name)
		snapshot := tc.state.Clone()
		app.Post(func() { state.Set(&snapshot) })
		app.Settle()
		if tc.state.Message != "" {
			surface.Find("id:plugin-status >> text:" + tc.state.Message)
		}
		more := surface.Find("id:plugin-import-more")
		if surface.Find("id:plugin-settings-page").Events.Has(nsgotest.EventFileDrop) != tc.allowed {
			t.Fatalf("%s：拖放入口与安装状态不符", tc.name)
		}
		if more.Props.Disabled == tc.allowed {
			t.Fatalf("%s：导入入口可用性与失败阶段不一致：Disabled=%v", tc.name, more.Props.Disabled)
		}
		before := imports
		if tc.allowed {
			surface.Press("id:plugin-import-more")
			surface.Press("id:plugin-import-local")
			if imports != before+1 {
				t.Fatalf("%s：导入请求 = %d，期望 %d", tc.name, imports, before+1)
			}
		} else {
			if surface.Exists("id:plugin-import-local") || imports != before {
				t.Fatalf("%s：不可用状态仍允许继续导入", tc.name)
			}
			if got := surface.Find("id:plugin-unavailable-hint").Text; got != pluginSettingsUnavailableHint(tc.state.Message) {
				t.Fatalf("%s：不可用说明未跟随具体分类：%q", tc.name, got)
			}
		}
	}
}

// TestPluginSettingsPreviewRiskDialog 是纯展示测试：预览字段可见，点击安装
// 只打开风险弹层，取消/遮罩不安装，真实确认按钮才调用 Confirm。
func TestPluginSettingsPreviewRiskDialog(t *testing.T) {
	preview := install.Preview{
		Manifest: manifest.Manifest{
			ID: "example.local", Name: "示例插件", Version: "1.0.0",
			Description: "仅用于无头展示测试", Capabilities: []string{"clipboard.read"},
		},
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "example.nspp"},
	}
	state := installflow.State{Revision: 7, Phase: installflow.Previewing, Preview: &preview}
	confirmed, canceled := 0, 0

	app := nsgotest.StartApp(t, func(scope *core.Scope) {
		section := core.NewSignal(scope, SectionPlugins)
		openSettingsTestContent(t, scope, Content(scope, Options{
			Section: section,
			Plugins: InstallViewOptions{
				State:   func() installflow.State { return state },
				Refresh: func() {},
				Confirm: func(revision uint64) {
					if revision != 7 {
						t.Errorf("确认的预览版本 = %d", revision)
					}
					confirmed++
				},
				Cancel: func() { canceled++ },
				Touch:  func() {},
			},
		}))
	}, testDesktopEnvironment())

	surface := settingsTestSurface(t, app)
	for _, id := range []string{
		"plugin-preview", "plugin-preview-name", "plugin-preview-current-version",
		"plugin-preview-version", "plugin-preview-source", "plugin-preview-capabilities",
	} {
		surface.Find("id:" + id)
	}

	// 安装按钮只打开风险弹层，不提交。
	surface.Press("id:plugin-risk-open")
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	summary := surface.Find("id:plugin-risk-summary")
	if summary.Bounds().Size.Height == 0 || !strings.Contains(summary.Text, "本地文件 · example.nspp") ||
		!strings.Contains(summary.Text, "默认启用") || !strings.Contains(summary.Text, "声明能力：读取剪贴板") {
		t.Fatalf("新装确认缺少来源、能力或启用说明：%s", summary.Text)
	}
	if confirmed != 0 {
		t.Fatalf("打开风险弹层即确认了 %d 次", confirmed)
	}

	// 遮罩覆盖整窗，弹层中心落在右侧内容视口（左菜单以 200 宽占位）。
	windowSize := surface.Find("id:app-settings").Bounds().Size
	if backdrop := surface.Find("id:plugin-risk-backdrop").Bounds().Size; backdrop != windowSize {
		t.Fatalf("风险遮罩仅覆盖 %v，窗口为 %v", backdrop, windowSize)
	}
	dialog := surface.Find("id:plugin-risk-dialog").Bounds()
	gotCenter := float32(dialog.Origin.X) + float32(dialog.Size.Width)/2
	wantCenter := float32(Width)/2 + float32(SidebarWidth)/2
	if gotCenter < wantCenter-2 || gotCenter > wantCenter+2 {
		t.Fatalf("风险弹层中心 X = %.1f，期望右内容视口中心 %.1f", gotCenter, wantCenter)
	}

	// 取消只关闭弹层，预览仍在，且不调用 Confirm/Cancel。
	surface.Press("id:plugin-risk-cancel")
	surface.WaitForGone("id:plugin-risk-dialog", time.Second)
	if !surface.Exists("id:plugin-preview") {
		t.Fatal("取消风险弹层后预览不应消失")
	}
	if confirmed != 0 || canceled != 0 {
		t.Fatalf("取消风险弹层产生副作用：confirm=%d cancel=%d", confirmed, canceled)
	}

	// 真实确认按钮才提交。
	surface.Press("id:plugin-risk-open")
	surface.WaitFor("id:plugin-risk-dialog", time.Second)
	surface.Press("id:plugin-risk-confirm")
	surface.WaitForGone("id:plugin-risk-dialog", time.Second)
	if confirmed != 1 {
		t.Fatalf("确认按钮调用 Confirm %d 次，期望 1 次", confirmed)
	}
	if canceled != 0 {
		t.Fatalf("确认安装不应调用 Cancel，实际 %d 次", canceled)
	}

	// 预览取消才清理会话资源。
	surface.Press("id:plugin-preview-cancel")
	surface.Settle()
	if canceled != 1 {
		t.Fatalf("预览取消调用 Cancel %d 次，期望 1 次", canceled)
	}
}

// TestPluginSettingsStatusText 确认状态文本优先使用快照 Message 并覆盖恢复态。
func TestPluginSettingsStatusText(t *testing.T) {
	cases := []struct {
		name  string
		state installflow.State
		want  string
	}{
		{name: "消息优先", state: installflow.State{Phase: installflow.Preparing, Message: "正在校验"}, want: "正在校验"},
		{name: "准备阶段", state: installflow.State{Phase: installflow.Preparing}, want: "正在准备插件包…"},
		{name: "恢复优先", state: installflow.State{Phase: installflow.Previewing, RecoveryRequired: true}, want: "安装状态需要恢复，已停止继续安装"},
		{name: "空闲无记录", state: installflow.State{Phase: installflow.Idle}, want: "尚未安装插件"},
		{name: "空闲有记录", state: installflow.State{Phase: installflow.Idle, Records: make([]catalog.Record, 2)}, want: "已安装 2 个插件"},
		{name: "预览", state: installflow.State{Phase: installflow.Previewing}, want: "请确认插件包信息"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := pluginSettingsStatusText(tc.state); got != tc.want {
				t.Fatalf("pluginSettingsStatusText() = %q，期望 %q", got, tc.want)
			}
		})
	}
}
