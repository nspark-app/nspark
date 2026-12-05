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

// setting 声明一个可以启动的 Windows 设置入口。
type setting struct {
	title    string
	uri      string
	icon     string
	keywords []string
}

// settings 是设置入口白名单，Open 只允许打开这里声明的 URI。
var settings = []setting{
	{title: "显示设置", uri: "ms-settings:display", icon: "laptop",
		keywords: []string{"display", "screen", "分辨率", "缩放"}},
	{title: "声音设置", uri: "ms-settings:sound", icon: "headphones",
		keywords: []string{"sound", "audio", "音量", "输出"}},
	{title: "网络和 Internet", uri: "ms-settings:network", icon: "wifi",
		keywords: []string{"network", "internet", "wifi", "网络", "以太网"}},
	{title: "蓝牙和其他设备", uri: "ms-settings:bluetooth", icon: "phone-laptop",
		keywords: []string{"bluetooth", "devices", "蓝牙", "设备"}},
	{title: "打印机和扫描仪", uri: "ms-settings:printers", icon: "document-text",
		keywords: []string{"printer", "scanner", "打印", "扫描"}},
	{title: "应用和功能", uri: "ms-settings:appsfeatures", icon: "apps-list",
		keywords: []string{"apps", "applications", "uninstall", "应用", "卸载", "程序"}},
	{title: "Windows 更新", uri: "ms-settings:windowsupdate", icon: "arrow-sync",
		keywords: []string{"update", "windows update", "更新", "补丁"}},
	{title: "个性化", uri: "ms-settings:personalization", icon: "paint-brush",
		keywords: []string{"personalization", "background", "wallpaper", "主题", "壁纸", "背景"}},
	{title: "隐私和安全性", uri: "ms-settings:privacy", icon: "shield",
		keywords: []string{"privacy", "security", "隐私", "安全", "权限"}},
	{title: "电源和睡眠", uri: "ms-settings:powersleep", icon: "lightbulb",
		keywords: []string{"power", "sleep", "battery", "电源", "睡眠", "电池"}},
	{title: "日期和时间", uri: "ms-settings:datetime", icon: "calendar-clock",
		keywords: []string{"date", "time", "timezone", "日期", "时间", "时区"}},
	{title: "关于", uri: "ms-settings:about", icon: "question-circle",
		keywords: []string{"about", "system info", "version", "关于", "系统信息", "版本"}},
}

// settingURIs 是 settings 的 URI 集合，用于 Open 的白名单校验。
var settingURIs = func() map[string]struct{} {
	uris := make(map[string]struct{}, len(settings))
	for _, s := range settings {
		uris[s.uri] = struct{}{}
	}
	return uris
}()

// SettingsEntries 立即返回一组固定的 Windows 设置入口，不访问磁盘或开始菜单。
func SettingsEntries() []search.Entry {
	entries := make([]search.Entry, 0, len(settings))
	for _, s := range settings {
		entries = append(entries, search.Entry{
			ID:       "setting:" + s.uri,
			Title:    s.title,
			Target:   s.uri,
			Kind:     search.Setting,
			Icon:     s.icon,
			Keywords: slices.Clone(s.keywords),
		})
	}
	return entries
}

// Open 使用系统 ShellExecute 打开 entry。
//
// 设置条目只能打开 settings 中声明的 ms-settings URI；程序条目只能打开开始菜单程序目录下的
// 常规 .lnk 文件。目标作为独立参数传给 ShellExecuteW，不经过命令行拼接。
func Open(entry search.Entry) error {
	target := entry.Target

	switch entry.Kind {
	case search.Setting:
		if _, ok := settingURIs[entry.Target]; !ok {
			return errors.New("windows: setting uri is not declared")
		}
	case search.Application:
		if err := validateShortcut(entry.Target); err != nil {
			return err
		}
	default:
		return fmt.Errorf("windows: unsupported entry kind %d", entry.Kind)
	}

	verb, err := win.UTF16PtrFromString("open")
	if err != nil {
		return fmt.Errorf("windows: encode verb: %w", err)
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
