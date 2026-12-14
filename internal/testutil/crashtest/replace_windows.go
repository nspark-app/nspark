//go:build windows && integration

// Package crashtest 在同目录替换前后强制结束测试子进程，验证重开时的文件状态。
package crashtest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"
)

const (
	directoryKey = "NSPARK_TEST_REPLACE_DIRECTORY"
	stageKey     = "NSPARK_TEST_REPLACE_STAGE"
	ready        = "nspark-replace-ready"
)

// ChildDirectory 仅在父测试显式指定目录和提交点时启用子进程逻辑。
func ChildDirectory() string {
	switch os.Getenv(stageKey) {
	case "before", "after":
		return os.Getenv(directoryKey)
	default:
		return ""
	}
}

// PauseAtReplace 在文件已同步关闭、内存状态尚未发布时等待父进程退出指令。
func PauseAtReplace(root *os.Root) func(string, string) error {
	return func(source, target string) error {
		if os.Getenv(stageKey) == "after" {
			if err := root.Rename(source, target); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(os.Stdout, ready); err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, os.Stdin)
		return errors.New("父进程提前关闭了控制管道")
	}
}

// Interrupt 只结束本次启动的子进程，等待系统释放文件锁后再返回。
func Interrupt(test *testing.T, child, directory, stage string) {
	test.Helper()
	executable, err := os.Executable()
	if err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(test.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^"+regexp.QuoteMeta(child)+"$")
	command.Env = append(os.Environ(), directoryKey+"="+directory, stageKey+"="+stage)
	command.Stderr = os.Stderr
	input, err := command.StdinPipe()
	if err != nil {
		test.Fatal(err)
	}
	defer input.Close()
	output, err := command.StdoutPipe()
	if err != nil {
		test.Fatal(err)
	}
	if err := command.Start(); err != nil {
		test.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	lines := bufio.NewScanner(output)
	for lines.Scan() {
		if lines.Text() != ready {
			test.Log(lines.Text())
			continue
		}
		if err := command.Process.Kill(); err != nil {
			test.Fatal(err)
		}
		var exitErr *exec.ExitError
		if err := command.Wait(); !errors.As(err, &exitErr) || ctx.Err() != nil {
			test.Fatalf("未能在指定替换点结束子进程: %v", err)
		}
		return
	}
	test.Fatalf("子进程未到达替换点: %v", errors.Join(ctx.Err(), lines.Err(), command.Wait()))
}
