package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

const processQueryMaxOutput = 16 << 20

type processQueryResponse struct {
	Version  int    `json:"version"`
	Stdout   string `json:"stdout"`
	ExitCode int    `json:"exitCode"`
}

type processQueryOutput struct {
	// 不嵌入 Buffer，避免 io.Copy 通过 ReadFrom 跳过 Write 的上限。
	buffer   bytes.Buffer
	exceeded bool
}

func (output *processQueryOutput) Write(data []byte) (int, error) {
	if output.exceeded || len(data) > processQueryMaxOutput-output.buffer.Len() {
		output.exceeded = true
		return 0, errors.New("process query output limit exceeded")
	}
	return output.buffer.Write(data)
}

func (bridge *processBridge) handleQuery(call *core.HostCall) {
	request, err := decodeProcessLaunchRequest(call.Data)
	if err != nil {
		call.Reject(processHostError(ProcessInvalidRequestCode, "invalid process query"))
		return
	}
	if !processSupported() {
		call.Reject(processHostError(ProcessUnsupportedCode, "process query is not supported on this platform"))
		return
	}
	bridge.mu.Lock()
	if bridge.closed || !bridge.queryEnabled {
		bridge.mu.Unlock()
		call.Reject(processHostError(ProcessClosedCode, "process query is closed"))
		return
	}
	process, declared := bridge.allowed[request.ProcessID]
	if !declared {
		bridge.mu.Unlock()
		call.Reject(processHostError(ProcessNotFoundCode, "process was not declared"))
		return
	}
	if bridge.active >= 4 {
		bridge.mu.Unlock()
		call.Reject(processHostError(ProcessLimitCode, "process query unavailable"))
		return
	}
	bridge.active++
	bridge.starts.Add(1)
	life, root := bridge.life, bridge.root
	bridge.mu.Unlock()
	go func() {
		defer bridge.starts.Done()
		defer func() {
			bridge.mu.Lock()
			bridge.active--
			bridge.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(life, 20*time.Second)
		defer cancel()
		if !bridge.gate.allow(ctx, ProcessQueryMethod) {
			call.Reject(processHostError("EACCES", "process query permission denied"))
			return
		}
		if err := install.VerifyProcess(ctx, root, process); err != nil {
			call.Reject(processHostError(ProcessFailedCode, "process could not be verified"))
			return
		}
		command := exec.CommandContext(ctx, filepath.Join(root, filepath.FromSlash(process.Path)), request.Args...)
		configureProcess(command)
		command.Dir = root
		if process.WorkingDirectory != "" {
			command.Dir = filepath.Join(root, filepath.FromSlash(process.WorkingDirectory))
		}
		command.Env = safeProcessEnvironment()
		command.WaitDelay = time.Second
		var output processQueryOutput
		command.Stdout, command.Stderr = &output, io.Discard
		err := command.Run()
		if ctx.Err() != nil {
			call.Reject(processHostError(ProcessTimeoutCode, "process query cancelled or timed out"))
			return
		}
		// 非零退出会优先返回 ExitError，仍需单独排除写入失败的部分结果。
		_, exited := errors.AsType[*exec.ExitError](err)
		if output.exceeded || (err != nil && !exited) || !utf8.Valid(output.buffer.Bytes()) {
			call.Reject(processHostError(ProcessFailedCode, "process query failed"))
			return
		}
		call.Resolve(processQueryResponse{
			Version: ProcessVersion, Stdout: output.buffer.String(), ExitCode: command.ProcessState.ExitCode(),
		})
	}()
}
