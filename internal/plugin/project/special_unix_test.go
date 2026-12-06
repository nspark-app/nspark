//go:build unix

package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestPackRejectsSpecialFile 验证资源目录中的特殊文件被拒绝。
//
// Windows 难以在普通临时目录创建 FIFO 等特殊文件，该用例只在 Unix 构建中
// 运行；Windows 路径仍由 WalkDir 的类型判断拒绝。
func TestPackRejectsSpecialFile(t *testing.T) {
	dir, _ := createTestProject(t)
	specialDir := filepath.Join(dir, "special")
	if err := os.Mkdir(specialDir, 0o755); err != nil {
		t.Fatalf("Mkdir(special) error = %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(specialDir, "pipe"), 0o644); err != nil {
		t.Skipf("creating FIFO is unavailable: %v", err)
	}
	compile := stubBundle(t, "console.log('special');\n")

	output := filepath.Join(t.TempDir(), "special.nspark")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
		Resources: []string{"special"},
		Policy:    testPolicy(),
	}, compile)
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Pack() error = %v, want ErrUnsafePath", err)
	}
	mustNotExist(t, output)
}
