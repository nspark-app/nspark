package windows

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	win "golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/search"
)

func TestScanPrograms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files map[string]string // 相对路径映射到展示名称；空值表示不应产生条目。
	}{
		{
			name: "user programs root",
			files: map[string]string{
				"记事本 - 快捷方式.lnk":                       "记事本",
				"Tools.lnk/Text Editor - Shortcut.LNK": "Text Editor",
				"Browser.url":                          "",
				".lnk":                                 "",
			},
		},
		{
			name: "common programs root",
			files: map[string]string{
				"Paint.lnk":                   "Paint",
				"System/Resource Monitor.lnk": "Resource Monitor",
				"Old.lnk.bak":                 "",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			wantTitles := make(map[string]string, len(tt.files))
			for rel, title := range tt.files {
				path := filepath.Join(root, rel)
				writeProgramFixture(t, path)
				if title != "" {
					wantTitles[path] = title
				}
			}

			got, err := scanPrograms(t.Context(), root)
			if err != nil {
				t.Fatalf("scanPrograms() error = %v", err)
			}
			if len(got) != len(wantTitles) {
				t.Fatalf("scanPrograms() = %+v, want %d entries", got, len(wantTitles))
			}

			gotTitles := make(map[string]string, len(got))
			for _, entry := range got {
				if entry.Kind != search.Application {
					t.Errorf("entry %q kind = %v, want Application", entry.Title, entry.Kind)
				}
				gotTitles[entry.Target] = entry.Title
			}
			if !maps.Equal(gotTitles, wantTitles) {
				t.Errorf("shortcut paths and titles = %v, want %v", gotTitles, wantTitles)
			}
		})
	}
}

func TestScanProgramsMissingRoot(t *testing.T) {
	t.Parallel()

	root := filepath.Join(t.TempDir(), "missing")
	got, err := scanPrograms(t.Context(), root)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("scanPrograms() error = %v, want fs.ErrNotExist", err)
	}
	if len(got) != 0 {
		t.Errorf("scanPrograms() = %+v, want no entries", got)
	}
}

func TestScanProgramsCanceled(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeProgramFixture(t, filepath.Join(root, "Paint.lnk"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := scanPrograms(ctx, root)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("scanPrograms() error = %v, want context.Canceled", err)
	}
	if len(got) != 0 {
		t.Errorf("scanPrograms() = %+v, want no entries after cancellation", got)
	}
}

func TestDedupeKeepsFirstEntryForEachID(t *testing.T) {
	t.Parallel()

	user := search.Entry{ID: "app:user", Title: "Paint", Target: `User\Paint.lnk`}
	common := search.Entry{ID: "app:common", Title: "Paint", Target: `Common\Paint.lnk`}
	duplicate := user
	duplicate.Target = `USER\PAINT.LNK`

	// 同名的不同快捷方式应保留，相同 ID 只保留第一次出现的条目。
	got := dedupe([]search.Entry{user, common, duplicate})
	if len(got) != 2 {
		t.Fatalf("dedupe() = %+v, want two entries", got)
	}
	if got[0].Target != user.Target || got[1].Target != common.Target {
		t.Errorf("dedupe() = %+v, want the original user entry followed by the common entry", got)
	}
}

func TestSettingsEntriesMatchKeywords(t *testing.T) {
	t.Parallel()

	entries := SettingsEntries()
	tests := []struct {
		name  string
		query string
	}{
		{name: "English keyword", query: "ScReEn"},
		{name: "Chinese keyword", query: "分辨率"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := search.Match(entries, tt.query)
			if !slices.ContainsFunc(got, func(entry search.Entry) bool {
				return entry.Kind == search.Setting && entry.Target == "ms-settings:display"
			}) {
				t.Errorf("Match(%q) = %+v, want the display setting among results", tt.query, got)
			}
		})
	}
}

func TestSettingsDeclarationsHaveOneTarget(t *testing.T) {
	t.Parallel()

	// 每个设置条目必须且只能声明 URI 或系统工具之一。
	for _, s := range settings {
		if (s.uri == "") == (s.exe == "") {
			t.Errorf("setting %q must declare exactly one of uri or exe", s.title)
		}
	}
}

func TestSettingsEntriesHaveUniqueIDsAndTargets(t *testing.T) {
	t.Parallel()

	entries := SettingsEntries()
	ids := make(map[string]struct{}, len(entries))
	targets := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.ID == "" || entry.Target == "" || entry.Title == "" {
			t.Errorf("entry %+v has an empty ID, target, or title", entry)
		}
		if entry.Kind != search.Setting {
			t.Errorf("entry %q kind = %v, want Setting", entry.Title, entry.Kind)
		}
		if _, ok := ids[entry.ID]; ok {
			t.Errorf("duplicate entry ID %q", entry.ID)
		}
		ids[entry.ID] = struct{}{}
		if _, ok := targets[entry.Target]; ok {
			t.Errorf("duplicate entry target %q", entry.Target)
		}
		targets[entry.Target] = struct{}{}
	}
}

func TestSettingsEntriesKeepStableIDsForCorrectedURIs(t *testing.T) {
	t.Parallel()

	// 修正实际打开目标时保留既有 ID，避免用户保存的排序或引用失效。
	tests := []struct {
		name   string
		id     string
		target string
		title  string
	}{
		{
			name:   "network and internet",
			id:     "setting:ms-settings:network",
			target: "ms-settings:network-status",
			title:  "网络和 Internet",
		},
		{
			name:   "date and time",
			id:     "setting:ms-settings:datetime",
			target: "ms-settings:dateandtime",
			title:  "日期和时间",
		},
	}

	entries := SettingsEntries()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			index := slices.IndexFunc(entries, func(entry search.Entry) bool {
				return entry.ID == tt.id
			})
			if index < 0 {
				t.Fatalf("SettingsEntries() missing stable ID %q", tt.id)
			}

			entry := entries[index]
			if entry.Title != tt.title {
				t.Errorf("entry %q title = %q, want %q", tt.id, entry.Title, tt.title)
			}
			if entry.Target != tt.target {
				t.Errorf("entry %q target = %q, want %q", tt.id, entry.Target, tt.target)
			}
		})
	}
}

func TestSettingsWhitelistCoversRepresentativeTargets(t *testing.T) {
	t.Parallel()

	want := map[string]string{
		"ms-settings:":                                 "系统设置",
		"ms-settings:display-advanced":                 "高级显示设置",
		systemToolTarget("SystemPropertiesRemote.exe"): "远程设置",
	}

	found := make(map[string]struct{}, len(want))
	for _, entry := range SettingsEntries() {
		title, ok := want[entry.Target]
		if !ok {
			continue
		}
		found[entry.Target] = struct{}{}
		if entry.Title != title {
			t.Errorf("target %q title = %q, want %q", entry.Target, entry.Title, title)
		}
	}
	for target := range want {
		if _, ok := found[target]; !ok {
			t.Errorf("settings whitelist is missing target %q", target)
		}
	}
}

func TestResolveSettingAcceptsRepresentativeTargets(t *testing.T) {
	t.Parallel()

	// 只做白名单解析，不调用 Open，避免启动任何系统工具。
	systemDir, err := win.GetSystemDirectory()
	if err != nil {
		t.Fatalf("GetSystemDirectory() error = %v", err)
	}
	tests := []struct {
		name   string
		target string
		want   string
	}{
		{name: "root settings URI", target: "ms-settings:", want: "ms-settings:"},
		{name: "advanced display URI", target: "ms-settings:display-advanced", want: "ms-settings:display-advanced"},
		{name: "network status URI", target: "ms-settings:network-status", want: "ms-settings:network-status"},
		{name: "date and time URI", target: "ms-settings:dateandtime", want: "ms-settings:dateandtime"},
		{
			name:   "remote settings tool",
			target: systemToolTarget("SystemPropertiesRemote.exe"),
			want:   filepath.Join(systemDir, "SystemPropertiesRemote.exe"),
		},
		{
			name:   "control panel applet",
			target: systemToolTarget("appwiz.cpl"),
			want:   filepath.Join(systemDir, "appwiz.cpl"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := resolveSetting(tt.target)
			if err != nil {
				t.Fatalf("resolveSetting(%q) error = %v", tt.target, err)
			}
			if got != tt.want {
				t.Errorf("resolveSetting(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestResolveSettingRejectsUndeclaredTargets(t *testing.T) {
	t.Parallel()

	for _, target := range []string{
		"ms-settings:nspark-unlisted",
		// 旧 URI 已由 Windows 当前列表中的 network-status 与 dateandtime 取代。
		"ms-settings:network",
		"ms-settings:datetime",
		systemToolTarget("NSParkNotWhitelisted.exe"),
		"SystemPropertiesRemote.exe",
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()

			if got, err := resolveSetting(target); err == nil {
				t.Errorf("resolveSetting(%q) = %q, want error", target, got)
			}
		})
	}
}

func TestSystemToolPathRejectsPathComponents(t *testing.T) {
	t.Parallel()

	// 白名单文件名之外的内容不得进入系统目录拼接。
	for _, exe := range []string{
		"",
		`..\cmd.exe`,
		`C:\Windows\System32\cmd.exe`,
		"script.bat",
	} {
		t.Run(exe, func(t *testing.T) {
			t.Parallel()

			if got, err := systemToolPath(exe); err == nil {
				t.Errorf("systemToolPath(%q) = %q, want error", exe, got)
			}
		})
	}
}

func TestShellVerbUsesDefaultForCPL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target string
		want   string // 空字符串表示 nil，交由 Shell 使用默认 verb。
	}{
		{name: "control panel applet", target: "appwiz.cpl", want: ""},
		{name: "uppercase cpl extension", target: `C:\Windows\System32\POWERCFG.CPL`, want: ""},
		{name: "shortcut", target: "Paint.lnk", want: "open"},
		{name: "management console", target: "services.msc", want: "open"},
		{name: "executable", target: "taskmgr.exe", want: "open"},
		{name: "settings URI", target: "ms-settings:network-status", want: "open"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			verb, err := shellVerb(tt.target)
			if err != nil {
				t.Fatalf("shellVerb(%q) error = %v", tt.target, err)
			}

			if tt.want == "" {
				if verb != nil {
					t.Errorf("shellVerb(%q) 应为 nil，由 Shell 使用默认关联", tt.target)
				}
				return
			}
			if got := win.UTF16PtrToString(verb); got != tt.want {
				t.Errorf("shellVerb(%q) = %q, want %q", tt.target, got, tt.want)
			}
		})
	}
}

func TestOpenRejectsInvalidEntries(t *testing.T) {
	t.Parallel()

	// 目标均含 NUL，无法转换为 ShellExecuteW 参数。检查错误原因，确保命中前置校验。
	tests := []struct {
		name    string
		kind    search.Kind
		target  string
		wantErr string
	}{
		{
			name:    "unsupported kind",
			kind:    search.Kind(255),
			target:  "\x00",
			wantErr: "unsupported entry kind",
		},
		{
			name:    "undeclared setting URI",
			kind:    search.Setting,
			target:  "ms-settings:nspark-unlisted\x00",
			wantErr: "setting target is not declared",
		},
		{
			name:    "relative shortcut path",
			kind:    search.Application,
			target:  "Paint\x00.lnk",
			wantErr: "shortcut path is not absolute",
		},
		{
			name:    "non-shortcut target",
			kind:    search.Application,
			target:  filepath.Join(t.TempDir(), "Readme\x00.txt"),
			wantErr: "shortcut is not a .lnk file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			entry := search.Entry{Kind: tt.kind, Target: tt.target}
			err := Open(entry)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Open() error = %v, want error containing %q", err, tt.wantErr)
			}
		})
	}
}

func writeProgramFixture(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// 扫描只依赖文件类型和名称，不需要生成可启动的快捷方式。
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}
