//go:build windows

package runtime

import (
	"os/exec"
	"syscall"
)

// configureProcess 避免后台辅助程序启动时弹出独立控制台。
func configureProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
}

func processSupported() bool { return true }
