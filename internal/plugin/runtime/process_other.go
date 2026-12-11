//go:build !windows

package runtime

import "os/exec"

func configureProcess(command *exec.Cmd) {}

func processSupported() bool { return false }
