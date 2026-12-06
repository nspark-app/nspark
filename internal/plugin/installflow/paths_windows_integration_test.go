//go:build windows && integration

package installflow

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestWindowsJunctionRejected 使用真实 NTFS junction 验证路径检查。
//
// 该测试需要显式 `-tags integration`，不属于默认 headless 测试；所有目录
// 都是 t.TempDir 内的测试现场，PowerShell 只接收环境变量中的独立路径，
// 不拼接破坏性命令，也不接触真实用户数据或删除测试目标以外的内容。
func TestWindowsJunctionRejected(t *testing.T) {
	t.Run("data dir", func(t *testing.T) {
		realDir := t.TempDir()
		linkParent := t.TempDir()
		link := filepath.Join(linkParent, "data-junction")
		createJunction(t, link, realDir)

		if _, err := OpenLocalStore(context.Background(), link); !errors.Is(err, errInvalidPluginDataDir) {
			t.Fatalf("OpenLocalStore(junction) error = %v, want errInvalidPluginDataDir", err)
		}
	})

	t.Run("plugins child", func(t *testing.T) {
		dataDir := t.TempDir()
		target := filepath.Join(dataDir, "target")
		if err := os.Mkdir(target, 0o700); err != nil {
			t.Fatalf("Mkdir(%q) error = %v", target, err)
		}
		sentinel := filepath.Join(target, "sentinel.txt")
		if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
			t.Fatalf("WriteFile(%q) error = %v", sentinel, err)
		}
		link := filepath.Join(dataDir, storeDirname)
		createJunction(t, link, target)

		if _, err := OpenLocalStore(context.Background(), dataDir); !errors.Is(err, errInvalidPluginDataDir) {
			t.Fatalf("OpenLocalStore() error = %v, want errInvalidPluginDataDir", err)
		}
		if _, err := os.Lstat(sentinel); err != nil {
			t.Fatalf("target sentinel Lstat() error = %v, want preserved", err)
		}
	})
}

// createJunction 通过 PowerShell 创建测试 junction，并登记只删除链接的清理。
func createJunction(t *testing.T, link, target string) {
	t.Helper()

	const script = `New-Item -ItemType Junction -Path $env:NSPARK_TEST_JUNCTION_LINK -Target $env:NSPARK_TEST_JUNCTION_TARGET -ErrorAction Stop | Out-Null`
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.Env = append(os.Environ(),
		"NSPARK_TEST_JUNCTION_LINK="+link,
		"NSPARK_TEST_JUNCTION_TARGET="+target,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		var execErr *exec.Error
		if errors.As(err, &execErr) {
			t.Skipf("PowerShell 不可用: %v", err)
		}
		t.Fatalf("创建 junction 失败: %v\n%s", err, output)
	}
	// 只删除测试创建的链接本身，不递归进入目标。
	t.Cleanup(func() { _ = os.Remove(link) })
}
