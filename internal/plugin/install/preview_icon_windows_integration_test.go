//go:build windows && integration

package install

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestReadIconRejectsWindowsJunction 用真实 NTFS junction 覆盖根目录和中间段。
// 所有输入均为自制图像和独立测试目录，不执行包内内容，不读取用户插件。
func TestReadIconRejectsWindowsJunction(t *testing.T) {
	for _, name := range []string{"root", "intermediate"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			base := t.TempDir()
			target := t.TempDir()
			data := makePNG(t, 2, 2)
			sentinel := writeIconFile(t, target, "icon.png", data)
			link := filepath.Join(base, "assets")
			createIconJunction(t, base, link, target)

			dir, icon := base, "assets/icon.png"
			if name == "root" {
				dir, icon = link, "icon.png"
			}
			if _, err := readIconData(context.Background(), dir, icon); !errors.Is(err, errIconUnsafe) {
				t.Fatalf("readIconData(junction) error = %v, want errIconUnsafe", err)
			}
			got, err := os.ReadFile(sentinel)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("junction target changed: bytes=%d error=%v", len(got), err)
			}
		})
	}
}

// createIconJunction 只在已知测试根内创建和清理链接本身，不递归进入目标。
func createIconJunction(t *testing.T, base, link, target string) {
	t.Helper()

	rel, err := filepath.Rel(base, link)
	if err != nil || !filepath.IsAbs(base) || !filepath.IsAbs(link) || !filepath.IsLocal(rel) || rel == "." {
		t.Fatalf("junction link is outside test root: %q", link)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const script = `New-Item -ItemType Junction -Path $env:NSPARK_ICON_JUNCTION_LINK -Target $env:NSPARK_ICON_JUNCTION_TARGET -ErrorAction Stop | Out-Null`
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(),
		"NSPARK_ICON_JUNCTION_LINK="+link,
		"NSPARK_ICON_JUNCTION_TARGET="+target,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create icon junction: %v\n%s", err, output)
	}
	t.Cleanup(func() {
		if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("remove test junction itself: %v", err)
		}
	})
}
