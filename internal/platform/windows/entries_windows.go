//go:build windows

// Package windows 提供 NSpark 在 Windows 上的本地搜索入口。
package windows

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/search"
)

// shellExecuteW 是 shell32.dll 的 ShellExecuteW。ShellExecute 的返回值小于等于 32
// 表示失败，但它不保证设置 GetLastError，因此这里直接检查返回值。
var shellExecuteW = win.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteW")

// Applications 扫描并返回开始菜单中的程序入口。
//
// 扫描范围仅限当前用户与公共 Start Menu Programs Known Folder，不遍历任意磁盘，
// 也不跟随目录链接。无论部分目录失败还是被取消，都返回已经收集到的条目，
// 并通过 errors.Join 报告错误。
func Applications(ctx context.Context) ([]search.Entry, error) {
	var (
		entries []search.Entry
		errs    []error
	)

	folders := []struct {
		id   *win.KNOWNFOLDERID
		name string
	}{
		{id: win.FOLDERID_Programs, name: "user programs"},
		{id: win.FOLDERID_CommonPrograms, name: "common programs"},
	}

	for _, folder := range folders {
		if ctx.Err() != nil {
			break
		}

		root, err := win.KnownFolderPath(folder.id, win.KF_FLAG_DEFAULT)
		if err != nil {
			errs = append(errs, fmt.Errorf("locate %s: %w", folder.name, err))
			continue
		}

		found, err := scanPrograms(ctx, root)
		entries = append(entries, found...)
		// 取消产生的扫描错误由下面的 ctx.Err() 统一报告，避免重复。
		if err != nil && ctx.Err() == nil {
			errs = append(errs, fmt.Errorf("scan %s: %w", folder.name, err))
		}
	}

	entries = dedupe(entries)
	if err := ctx.Err(); err != nil {
		errs = append(errs, err)
		return entries, errors.Join(errs...)
	}
	slices.SortFunc(entries, compareEntry)

	return entries, errors.Join(errs...)
}

// scanPrograms 扫描 root 下的 .lnk 快捷方式。
//
// 只接受常规文件，跳过符号链接和其他特殊文件；filepath.WalkDir 本身不会跟随目录链接。
// 单个目录不可读时记录错误并继续，保留其他可读条目。
func scanPrograms(ctx context.Context, root string) ([]search.Entry, error) {
	var (
		entries []search.Entry
		errs    []error
	)

	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return err
			}
			// 记录无法读取的嵌套项，继续扫描其他可读条目。
			errs = append(errs, err)
			return nil
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if d.IsDir() || d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		if !strings.EqualFold(filepath.Ext(d.Name()), ".lnk") {
			return nil
		}

		title := shortcutTitle(d.Name())
		if title == "" {
			return nil
		}

		entries = append(entries, search.Entry{
			ID:     "app:" + strings.ToLower(filepath.Clean(path)),
			Title:  title,
			Target: path,
			Kind:   search.Application,
		})
		return nil
	})
	if walkErr != nil {
		errs = append(errs, walkErr)
	}
	return entries, errors.Join(errs...)
}

// shortcutTitle 把快捷方式文件名转换为展示名称。
func shortcutTitle(name string) string {
	title := strings.TrimSuffix(name, filepath.Ext(name))
	for _, suffix := range []string{" - Shortcut", " - 快捷方式"} {
		title = strings.TrimSuffix(title, suffix)
	}
	return strings.TrimSpace(title)
}

// dedupe 按 ID 去除重复条目，保留第一次出现的条目。
func dedupe(entries []search.Entry) []search.Entry {
	if len(entries) < 2 {
		return entries
	}

	seen := make(map[string]struct{}, len(entries))
	unique := make([]search.Entry, 0, len(entries))
	for _, entry := range entries {
		if _, ok := seen[entry.ID]; ok {
			continue
		}
		seen[entry.ID] = struct{}{}
		unique = append(unique, entry)
	}
	return unique
}

// compareEntry 按标题和 ID 排序，保证扫描结果顺序稳定。
func compareEntry(a, b search.Entry) int {
	if c := strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
		return c
	}
	return strings.Compare(a.ID, b.ID)
}

// systemToolTargetPrefix 标记设置条目中的非 URI 系统工具目标。
//
// 条目 Target 使用该前缀加固定文件名，使 ID 不随本机系统目录变化；打开时再从
// Windows 系统目录解析真实路径。
const systemToolTargetPrefix = "systemtool:"

// setting 声明一个可以启动的 Windows 设置入口。
//
// uri 与 exe 互斥：URI 条目直接交给 ShellExecute；exe 条目保存 Windows 系统目录下的
// 固定文件名，打开时才与系统目录拼接。
type setting struct {
	title    string
	id       string // 可选的稳定 ID 后缀；目标 URI 修正后仍保留既有条目 ID。
	uri      string
	exe      string
	icon     string
	keywords []string
}

// settings 是设置入口白名单，Open 只允许打开这里声明的 URI 或系统工具。
//
// 条目按 Windows 设置的常用类别归组，只收录固定目标；exe 仅使用 Windows 系统目录
// 下的文件名，不包含参数或 shell 命令，也不包含会立即改变系统配置的操作。
var settings = []setting{
	// 系统
	{title: "系统设置", uri: "ms-settings:",
		keywords: []string{"settings", "system settings", "设置"}},
	{title: "显示设置", uri: "ms-settings:display", icon: "laptop",
		keywords: []string{"display", "screen", "分辨率", "缩放"}},
	{title: "高级显示设置", uri: "ms-settings:display-advanced",
		keywords: []string{"advanced display", "display adapter", "刷新率", "显示适配器", "高级显示"}},
	{title: "夜间模式", uri: "ms-settings:nightlight",
		keywords: []string{"night light", "nightlight", "夜间模式", "护眼"}},
	{title: "声音设置", uri: "ms-settings:sound", icon: "headphones",
		keywords: []string{"sound", "audio", "音量", "输出"}},
	{title: "通知", uri: "ms-settings:notifications",
		keywords: []string{"notification", "notifications", "通知", "提醒"}},
	{title: "电源和睡眠", uri: "ms-settings:powersleep", icon: "lightbulb",
		keywords: []string{"power", "sleep", "battery", "电源", "睡眠", "电池"}},
	{title: "存储", uri: "ms-settings:storagesense",
		keywords: []string{"storage", "disk space", "存储", "磁盘空间", "清理"}},
	{title: "远程桌面", uri: "ms-settings:remotedesktop",
		keywords: []string{"remote desktop", "rdp", "远程桌面", "远程连接"}},
	{title: "投影到此电脑", uri: "ms-settings:project",
		keywords: []string{"project", "projecting", "投影", "无线显示"}},
	{title: "恢复", uri: "ms-settings:recovery",
		keywords: []string{"recovery", "reset", "恢复", "重置", "还原"}},
	{title: "开发者选项", uri: "ms-settings:developers",
		keywords: []string{"developer", "developers", "开发者", "开发人员"}},
	{title: "关于", uri: "ms-settings:about", icon: "question-circle",
		keywords: []string{"about", "system info", "version", "关于", "系统信息", "版本"}},

	// 蓝牙和其他设备
	{title: "蓝牙和其他设备", uri: "ms-settings:bluetooth", icon: "phone-laptop",
		keywords: []string{"bluetooth", "devices", "蓝牙", "设备"}},
	{title: "打印机和扫描仪", uri: "ms-settings:printers", icon: "document-text",
		keywords: []string{"printer", "scanner", "打印", "扫描"}},
	{title: "鼠标", uri: "ms-settings:mousetouchpad",
		keywords: []string{"mouse", "touchpad", "鼠标", "触摸板"}},
	{title: "USB", uri: "ms-settings:usb",
		keywords: []string{"usb", "设备"}},
	{title: "摄像头", uri: "ms-settings:camera",
		keywords: []string{"camera", "webcam", "摄像头", "相机"}},

	// 网络和 Internet
	{title: "网络和 Internet", id: "ms-settings:network", uri: "ms-settings:network-status", icon: "wifi",
		keywords: []string{"network", "internet", "wifi", "网络", "以太网"}},
	{title: "WLAN", uri: "ms-settings:network-wifi",
		keywords: []string{"wifi", "wlan", "wireless", "无线", "无线网络"}},
	{title: "以太网", uri: "ms-settings:network-ethernet",
		keywords: []string{"ethernet", "有线", "以太网"}},
	{title: "VPN", uri: "ms-settings:network-vpn",
		keywords: []string{"vpn", "虚拟专用网络"}},
	{title: "代理", uri: "ms-settings:network-proxy",
		keywords: []string{"proxy", "代理"}},
	{title: "飞行模式", uri: "ms-settings:network-airplanemode",
		keywords: []string{"airplane mode", "飞行模式", "飞行"}},

	// 个性化
	{title: "个性化", uri: "ms-settings:personalization", icon: "paint-brush",
		keywords: []string{"personalization", "background", "wallpaper", "主题", "壁纸", "背景"}},
	{title: "背景", uri: "ms-settings:personalization-background",
		keywords: []string{"background", "wallpaper", "背景", "壁纸"}},
	{title: "颜色", uri: "ms-settings:personalization-colors",
		keywords: []string{"color", "colors", "颜色", "主题色"}},
	{title: "锁屏界面", uri: "ms-settings:lockscreen",
		keywords: []string{"lock screen", "lockscreen", "锁屏", "锁屏界面"}},
	{title: "主题", uri: "ms-settings:themes",
		keywords: []string{"theme", "themes", "主题"}},
	{title: "任务栏", uri: "ms-settings:taskbar",
		keywords: []string{"taskbar", "任务栏"}},

	// 应用
	{title: "应用和功能", uri: "ms-settings:appsfeatures", icon: "apps-list",
		keywords: []string{"apps", "applications", "uninstall", "应用", "卸载", "程序"}},
	{title: "默认应用", uri: "ms-settings:defaultapps",
		keywords: []string{"default apps", "default", "默认应用", "默认程序"}},
	{title: "启动", uri: "ms-settings:startupapps",
		keywords: []string{"startup", "startup apps", "启动", "开机启动"}},

	// 账户
	{title: "登录选项", uri: "ms-settings:signinoptions",
		keywords: []string{"sign in", "sign-in", "登录", "登录选项"}},
	{title: "其他用户", uri: "ms-settings:otherusers",
		keywords: []string{"users", "other users", "用户", "其他用户"}},

	// 时间和语言
	{title: "日期和时间", id: "ms-settings:datetime", uri: "ms-settings:dateandtime", icon: "calendar-clock",
		keywords: []string{"date", "time", "timezone", "日期", "时间", "时区"}},
	{title: "语言和区域", uri: "ms-settings:regionlanguage",
		keywords: []string{"language", "region", "语言", "区域"}},
	{title: "键盘", uri: "ms-settings:keyboard",
		keywords: []string{"keyboard", "键盘"}},

	// 隐私和安全性
	{title: "隐私和安全性", uri: "ms-settings:privacy", icon: "shield",
		keywords: []string{"privacy", "security", "隐私", "安全", "权限"}},
	{title: "位置", uri: "ms-settings:privacy-location",
		keywords: []string{"location", "位置", "定位"}},
	{title: "麦克风", uri: "ms-settings:privacy-microphone",
		keywords: []string{"microphone", "麦克风"}},
	{title: "Windows 安全中心", uri: "ms-settings:windowsdefender",
		keywords: []string{"defender", "security center", "安全中心", "防火墙", "病毒"}},

	// Windows 更新
	{title: "Windows 更新", uri: "ms-settings:windowsupdate", icon: "arrow-sync",
		keywords: []string{"update", "windows update", "更新", "补丁"}},
	{title: "更新历史记录", uri: "ms-settings:windowsupdate-history",
		keywords: []string{"update history", "更新历史", "历史记录"}},
	{title: "高级选项", uri: "ms-settings:windowsupdate-options",
		keywords: []string{"advanced options", "高级选项", "更新设置"}},

	// 搜索
	{title: "搜索", uri: "ms-settings:search",
		keywords: []string{"search", "搜索"}},

	// 系统工具：exe 是 Windows 系统目录下的固定文件名，打开时才拼接完整路径。
	{title: "远程设置", exe: "SystemPropertiesRemote.exe",
		keywords: []string{"remote", "remote settings", "remote desktop", "远程", "远程设置", "远程桌面"}},
	{title: "系统属性", exe: "SystemPropertiesAdvanced.exe",
		keywords: []string{"system properties", "advanced system settings", "环境变量", "系统属性", "高级系统设置"}},
	{title: "计算机名", exe: "SystemPropertiesComputerName.exe",
		keywords: []string{"computer name", "system name", "计算机名", "设备名"}},
	{title: "系统保护", exe: "SystemPropertiesProtection.exe",
		keywords: []string{"system protection", "restore point", "系统保护", "还原点"}},
	{title: "设备管理器", exe: "devmgmt.msc",
		keywords: []string{"device manager", "driver", "设备管理器", "驱动"}},
	{title: "磁盘管理", exe: "diskmgmt.msc",
		keywords: []string{"disk management", "partition", "磁盘管理", "分区"}},
	{title: "服务", exe: "services.msc",
		keywords: []string{"services", "service", "服务"}},
	{title: "任务管理器", exe: "taskmgr.exe",
		keywords: []string{"task manager", "process", "任务管理器", "进程"}},
	{title: "控制面板", exe: "control.exe",
		keywords: []string{"control panel", "控制面板"}},
	{title: "程序和功能", exe: "appwiz.cpl",
		keywords: []string{"programs and features", "uninstall", "程序和功能", "卸载", "程序"}},
	{title: "网络连接", exe: "ncpa.cpl",
		keywords: []string{"network connections", "adapter", "网络连接", "网络适配器"}},
	{title: "电源选项", exe: "powercfg.cpl",
		keywords: []string{"power options", "power plan", "电源选项", "电源计划"}},
	{title: "系统信息", exe: "msinfo32.exe",
		keywords: []string{"system information", "msinfo", "系统信息", "系统信息工具"}},
}

// settingTarget 返回 setting 条目的稳定启动目标。
func settingTarget(s setting) string {
	if s.exe != "" {
		return systemToolTarget(s.exe)
	}
	return s.uri
}

// settingID 返回 setting 条目的稳定 ID 后缀。
//
// 目标 URI 可能随 Windows 文档修正而变化；显式 id 让已有条目 ID 保持不变，
// 避免用户保存的排序或引用失效。
func settingID(s setting) string {
	if s.id != "" {
		return s.id
	}
	return settingTarget(s)
}

// systemToolTarget 返回系统工具条目的稳定目标 ID。
func systemToolTarget(exe string) string {
	return systemToolTargetPrefix + exe
}

// settingURIs 是 settings 中 ms-settings URI 的集合，用于 Open 的白名单校验。
var settingURIs = func() map[string]struct{} {
	uris := make(map[string]struct{}, len(settings))
	for _, s := range settings {
		if s.uri != "" {
			uris[s.uri] = struct{}{}
		}
	}
	return uris
}()

// systemTools 把系统目标的稳定 ID 映射到 Windows 系统目录下的固定文件名。
var systemTools = func() map[string]string {
	tools := make(map[string]string, len(settings))
	for _, s := range settings {
		if s.exe != "" {
			tools[systemToolTarget(s.exe)] = s.exe
		}
	}
	return tools
}()

// SettingsEntries 立即返回一组固定的 Windows 设置入口，不访问磁盘或开始菜单。
//
// 系统工具条目的 Target 是稳定 ID，不是本机绝对路径；打开时才解析系统目录。
func SettingsEntries() []search.Entry {
	entries := make([]search.Entry, 0, len(settings))
	for _, s := range settings {
		target := settingTarget(s)
		entries = append(entries, search.Entry{
			ID:       "setting:" + settingID(s),
			Title:    s.title,
			Target:   target,
			Kind:     search.Setting,
			Icon:     s.icon,
			Keywords: slices.Clone(s.keywords),
		})
	}
	return entries
}

// shellVerb 返回 ShellExecuteW 使用的 verb 指针，nil 表示使用系统默认关联。
//
// .cpl 的 cplfile 关联通常只注册 cplopen 而没有 open，强制 open 会失败；因此
// 交给 Shell 选择默认 verb，其他目标继续使用显式 open。
func shellVerb(target string) (*uint16, error) {
	if strings.EqualFold(filepath.Ext(target), ".cpl") {
		return nil, nil
	}

	verb, err := win.UTF16PtrFromString("open")
	if err != nil {
		return nil, fmt.Errorf("windows: encode verb: %w", err)
	}
	return verb, nil
}

// Open 使用系统 ShellExecute 打开 entry。
//
// 设置条目只能打开 settings 中声明的 ms-settings URI 或系统工具；程序条目只能打开
// 开始菜单程序目录下的常规 .lnk 文件。实际目标由固定清单解析得到，不经过查询输入
// 拼接，并作为独立参数传给 ShellExecuteW，不经过命令行；.cpl 使用系统默认 verb。
func Open(entry search.Entry) error {
	target, err := resolveTarget(entry)
	if err != nil {
		return err
	}

	verb, err := shellVerb(target)
	if err != nil {
		return err
	}
	file, err := win.UTF16PtrFromString(target)
	if err != nil {
		return fmt.Errorf("windows: encode target: %w", err)
	}

	result, _, _ := shellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(file)),
		0,
		0,
		uintptr(win.SW_SHOWNORMAL),
	)
	if result <= 32 {
		return fmt.Errorf("windows: shell execute failed with code %d", result)
	}
	return nil
}

// resolveTarget 校验 entry 并返回交给 ShellExecute 的实际目标。
func resolveTarget(entry search.Entry) (string, error) {
	switch entry.Kind {
	case search.Setting:
		return resolveSetting(entry.Target)
	case search.Application:
		if err := validateShortcut(entry.Target); err != nil {
			return "", err
		}
		return entry.Target, nil
	default:
		return "", fmt.Errorf("windows: unsupported entry kind %d", entry.Kind)
	}
}

// resolveSetting 在固定白名单中查找设置目标。
//
// URI 目标原样返回；系统工具目标把清单中的固定文件名与 Windows 系统目录拼接。
// 不在白名单中的目标一律拒绝，查询输入无法构造新的路径或命令。
func resolveSetting(target string) (string, error) {
	if _, ok := settingURIs[target]; ok {
		return target, nil
	}
	exe, ok := systemTools[target]
	if !ok {
		return "", errors.New("windows: setting target is not declared")
	}
	return systemToolPath(exe)
}

// systemToolPath 把固定的系统工具文件名解析为 Windows 系统目录下的完整路径。
//
// 文件名来自白名单常量，这里仍校验它不包含目录成分，只允许系统组件的扩展名，
// 防止白名单之外的路径或脚本进入 ShellExecute。
func systemToolPath(exe string) (string, error) {
	if exe == "" || filepath.Base(exe) != exe || exe == "." || exe == ".." {
		return "", errors.New("windows: invalid system tool name")
	}
	switch strings.ToLower(filepath.Ext(exe)) {
	case ".exe", ".msc", ".cpl":
	default:
		return "", errors.New("windows: unsupported system tool type")
	}

	dir, err := win.GetSystemDirectory()
	if err != nil {
		return "", fmt.Errorf("windows: locate system directory: %w", err)
	}
	target := filepath.Join(dir, exe)
	info, err := os.Lstat(target)
	if err != nil {
		return "", fmt.Errorf("windows: inspect system tool: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("windows: system tool is not a regular file")
	}
	return target, nil
}

// validateShortcut 确认 target 是开始菜单程序目录下的常规 .lnk 文件。
func validateShortcut(target string) error {
	if !filepath.IsAbs(target) {
		return errors.New("windows: shortcut path is not absolute")
	}
	if !strings.EqualFold(filepath.Ext(target), ".lnk") {
		return errors.New("windows: shortcut is not a .lnk file")
	}
	if !insidePrograms(target) {
		return errors.New("windows: shortcut is outside the start menu")
	}

	info, err := os.Lstat(target)
	if err != nil {
		return fmt.Errorf("windows: inspect shortcut: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("windows: shortcut is not a regular file")
	}
	return nil
}

// insidePrograms 报告 target 是否位于当前用户或公共开始菜单程序目录内。
func insidePrograms(target string) bool {
	target = filepath.Clean(target)
	for _, id := range []*win.KNOWNFOLDERID{win.FOLDERID_Programs, win.FOLDERID_CommonPrograms} {
		root, err := win.KnownFolderPath(id, win.KF_FLAG_DEFAULT)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(filepath.Clean(root), target)
		if err == nil && filepath.IsLocal(rel) {
			return true
		}
	}
	return false
}
