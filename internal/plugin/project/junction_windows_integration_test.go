//go:build integration && windows

package project

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// junctionScript 只定义参数并创建 junction，不把调用方路径拼进脚本文本。
const junctionScript = `param(
    [Parameter(Mandatory=$true)][string]$Path,
    [Parameter(Mandatory=$true)][string]$Target
)
New-Item -ItemType Junction -Path $Path -Target $Target -ErrorAction Stop | Out-Null
`

// makeJunction 使用 PowerShell 在新目录创建真实 Windows junction。
//
// junction 不要求符号链接权限；路径通过 -Path/-Target 参数传递，避免拼接
// 进脚本。创建失败直接终止测试，不复用 symlink 权限不足的 Skip。
func makeJunction(t *testing.T, link, target string) {
	t.Helper()

	scriptPath := filepath.Join(t.TempDir(), "junction.ps1")
	if err := os.WriteFile(scriptPath, []byte(junctionScript), 0o644); err != nil {
		t.Fatalf("WriteFile(junction.ps1) error = %v", err)
	}

	shell, err := exec.LookPath("powershell.exe")
	if err != nil {
		shell, err = exec.LookPath("pwsh.exe")
	}
	if err != nil {
		t.Fatalf("PowerShell is required to create a junction: %v", err)
	}

	cmd := exec.Command(shell,
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-File", scriptPath,
		"-Path", link,
		"-Target", target,
	)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create junction %q -> %q: %v\n%s", link, target, err, output)
	}
}

// TestCreateRejectsJunctionParent 验证创建父路径的 junction 被拒绝，
// 真实目标不会出现新目录。
func TestCreateRejectsJunctionParent(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatalf("Mkdir(real) error = %v", err)
	}
	link := filepath.Join(base, "link")
	makeJunction(t, link, real)
	before := snapshotTree(t, real)

	target := filepath.Join(link, "minimal")
	_, err := Create(context.Background(), target, testCreateOptions())
	if !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("Create() error = %v, want ErrInvalidTarget", err)
	}
	mustNotExist(t, filepath.Join(real, "minimal"))
	assertTreeEqual(t, before, snapshotTree(t, real))
}

// TestPackRejectsJunctionProjectRoot 验证项目根祖先的 junction 被拒绝。
func TestPackRejectsJunctionProjectRoot(t *testing.T) {
	dir, _ := createTestProject(t)
	base := t.TempDir()
	link := filepath.Join(base, "project-link")
	makeJunction(t, link, filepath.Dir(dir))
	linkedProject := filepath.Join(link, filepath.Base(dir))
	before := snapshotTree(t, dir)

	output := filepath.Join(t.TempDir(), "linked.nspark")
	_, err := packWithCompiler(context.Background(), linkedProject, output,
		PackOptions{Policy: testPolicy()}, unusedCompiler(t))
	if !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("Pack() error = %v, want ErrInvalidTarget", err)
	}
	mustNotExist(t, output)
	assertTreeEqual(t, before, snapshotTree(t, dir))
}

// TestPackRejectsJunctionOutputParent 验证输出父路径的 junction 被拒绝，
// 真实目标没有输出或暂存目录。
func TestPackRejectsJunctionOutputParent(t *testing.T) {
	dir, _ := createTestProject(t)
	base := t.TempDir()
	realOut := filepath.Join(base, "real-out")
	if err := os.Mkdir(realOut, 0o755); err != nil {
		t.Fatalf("Mkdir(real-out) error = %v", err)
	}
	link := filepath.Join(base, "out-link")
	makeJunction(t, link, realOut)
	before := snapshotTree(t, realOut)

	output := filepath.Join(link, "linked.nspark")
	_, err := packWithCompiler(context.Background(), dir, output,
		PackOptions{Policy: testPolicy()}, stubBundle(t, "console.log('junction');\n"))
	if !errors.Is(err, ErrInvalidOutput) {
		t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
	}
	mustNotExist(t, filepath.Join(realOut, "linked.nspark"))
	assertNoStaging(t, realOut)
	assertTreeEqual(t, before, snapshotTree(t, realOut))
}

// TestPackRejectsJunctionInsideRoot 验证项目根内配置、源与资源路径的
// junction 都被拒绝，且真实目标零新产物。
func TestPackRejectsJunctionInsideRoot(t *testing.T) {
	t.Run("config", func(t *testing.T) {
		dir, _ := createTestProject(t)
		realConfig := t.TempDir()
		makeJunction(t, filepath.Join(dir, "src", "nsgo.yaml"), realConfig)
		before := snapshotTree(t, realConfig)

		compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
			// 模拟 bundler.setupScript：忽略读取 junction 的错误并继续。
			_, _ = fs.ReadFile(fsys, "src/nsgo.yaml")

			return "console.log('config-junction');\n", nil
		})
		outParent := t.TempDir()
		output := filepath.Join(outParent, "config-junction.nspark")
		_, err := packWithCompiler(context.Background(), dir, output,
			PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrCompile) || !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("Pack() error = %v, want ErrCompile/ErrUnsafePath", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
		assertTreeEqual(t, before, snapshotTree(t, realConfig))
	})

	t.Run("source", func(t *testing.T) {
		dir, _ := createTestProject(t)
		realSource := t.TempDir()
		makeJunction(t, filepath.Join(dir, "src", "link.tsx"), realSource)
		before := snapshotTree(t, realSource)

		output := filepath.Join(t.TempDir(), "source-junction.nspark")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Source: "src/link.tsx",
			Policy: testPolicy(),
		}, unusedCompiler(t))
		if !errors.Is(err, ErrInvalidSource) || !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("Pack() error = %v, want ErrInvalidSource/ErrUnsafePath", err)
		}
		mustNotExist(t, output)
		assertTreeEqual(t, before, snapshotTree(t, realSource))
	})

	t.Run("resource root", func(t *testing.T) {
		dir, _ := createTestProject(t)
		realResource := t.TempDir()
		if err := os.WriteFile(filepath.Join(realResource, "secret.txt"), []byte("secret"), 0o644); err != nil {
			t.Fatalf("WriteFile(secret.txt) error = %v", err)
		}
		makeJunction(t, filepath.Join(dir, "data-link"), realResource)
		before := snapshotTree(t, realResource)

		output := filepath.Join(t.TempDir(), "resource-junction.nspark")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Resources: []string{"data-link"},
			Policy:    testPolicy(),
		}, stubBundle(t, "console.log('resource-junction');\n"))
		if !errors.Is(err, ErrUnsafeResource) || !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("Pack() error = %v, want ErrUnsafeResource/ErrUnsafePath", err)
		}
		mustNotExist(t, output)
		assertTreeEqual(t, before, snapshotTree(t, realResource))
	})

	t.Run("resource child", func(t *testing.T) {
		dir, _ := createTestProject(t)
		writeFile(t, dir, "data/keep.txt", "keep")
		realResource := t.TempDir()
		makeJunction(t, filepath.Join(dir, "data", "linkdir"), realResource)
		before := snapshotTree(t, realResource)

		output := filepath.Join(t.TempDir(), "child-junction.nspark")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Resources: []string{"data"},
			Policy:    testPolicy(),
		}, stubBundle(t, "console.log('child-junction');\n"))
		if !errors.Is(err, ErrUnsafeResource) || !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("Pack() error = %v, want ErrUnsafeResource/ErrUnsafePath", err)
		}
		mustNotExist(t, output)
		assertTreeEqual(t, before, snapshotTree(t, realResource))
	})
}
