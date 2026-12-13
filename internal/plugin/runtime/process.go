package runtime

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// ProcessVersion 是辅助程序 Host API 的独立版本。
	ProcessVersion = 1
	// ProcessLaunchMethod 请求启动清单登记的包内辅助程序。
	ProcessLaunchMethod = "process.launch"
	// ProcessWaitMethod 等待已启动辅助程序退出并取得退出结果。
	ProcessWaitMethod = "process.wait"
	// ProcessQueryMethod 执行受限辅助程序调用，并返回有界标准输出。
	ProcessQueryMethod = "process.query"
	processMaxActive   = 16
	processMaxResults  = 64
	processMaxWaiters  = 64
	processMaxArgs     = 64
	processMaxArgSize  = 4096
	processMaxArgBytes = 64 << 10
	processMaxWait     = 25 * time.Second
)

const (
	ProcessInvalidRequestCode = "ERR_NSPARK_PROCESS_INVALID_REQUEST"
	ProcessClosedCode         = "ERR_NSPARK_PROCESS_CLOSED"
	ProcessNotFoundCode       = "ERR_NSPARK_PROCESS_NOT_FOUND"
	ProcessLimitCode          = "ERR_NSPARK_PROCESS_LIMIT"
	ProcessTimeoutCode        = "ERR_NSPARK_PROCESS_TIMEOUT"
	ProcessFailedCode         = "ERR_NSPARK_PROCESS_FAILED"
	ProcessUnsupportedCode    = "ERR_NSPARK_PROCESS_UNSUPPORTED"
)

var ErrProcessInvalidRequest = errors.New("plugin runtime: invalid process request")

type processLaunchRequest struct {
	Version   int      `json:"version"`
	ProcessID string   `json:"processId"`
	Args      []string `json:"args,omitzero"`
}

type processLaunchResponse struct {
	Version   int    `json:"version"`
	ProcessID string `json:"processId"`
	PID       int    `json:"pid"`
}

type processWaitRequest struct {
	Version   int    `json:"version"`
	ProcessID string `json:"processId"`
	TimeoutMS int    `json:"timeoutMs,omitzero"`
}

type processWaitResponse struct {
	Version   int    `json:"version"`
	ProcessID string `json:"processId"`
	Exited    bool   `json:"exited"`
	ExitCode  int    `json:"exitCode"`
}

type managedProcess struct {
	id   string
	cmd  *exec.Cmd
	done chan struct{}

	result processWaitResponse
}

// processBridge 只管理当前插件实例访问的辅助程序，不把进程对象或句柄交给插件。
// 所有目标均来自已经通过安装校验的 manifest.Process。
type processBridge struct {
	gate         *permissionGate
	mu           sync.Mutex
	closed       bool
	active       int
	waiters      int
	life         context.Context
	cancel       context.CancelFunc
	starts       sync.WaitGroup
	waits        sync.WaitGroup
	closeDone    chan struct{}
	root         string
	allowed      map[string]manifest.Process
	hosts        map[*core.Host]struct{}
	processes    map[string]*managedProcess
	completed    []string
	queryEnabled bool
	queryOnly    bool
}

func newProcessBridge(life context.Context, root string, processes []manifest.Process) *processBridge {
	if life == nil {
		life = context.Background()
	}
	life, cancel := context.WithCancel(life)
	allowed := make(map[string]manifest.Process, len(processes))
	for _, process := range processes {
		allowed[process.ID] = process
	}
	return &processBridge{
		life: life, cancel: cancel, root: root, allowed: allowed, closeDone: make(chan struct{}),
		hosts: make(map[*core.Host]struct{}), processes: make(map[string]*managedProcess),
	}
}

func (b *processBridge) methods() []string {
	if b == nil {
		return nil
	}
	if b.queryOnly {
		return []string{ProcessQueryMethod}
	}
	methods := []string{ProcessLaunchMethod, ProcessWaitMethod}
	if b.queryEnabled {
		methods = append(methods, ProcessQueryMethod)
	}
	return methods
}

func (b *processBridge) attach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return
	}
	if _, exists := b.hosts[host]; exists {
		b.mu.Unlock()
		return
	}
	b.hosts[host] = struct{}{}
	if !b.queryOnly {
		host.Handle(ProcessLaunchMethod, b.handleLaunch)
		host.Handle(ProcessWaitMethod, b.handleWait)
	}
	if b.queryEnabled {
		host.Handle(ProcessQueryMethod, b.handleQuery)
	}
	b.mu.Unlock()
}

func (b *processBridge) detach(host *core.Host) {
	if b == nil || host == nil {
		return
	}
	b.mu.Lock()
	if _, exists := b.hosts[host]; !exists {
		b.mu.Unlock()
		return
	}
	delete(b.hosts, host)
	host.RemoveHandler(ProcessLaunchMethod)
	host.RemoveHandler(ProcessWaitMethod)
	host.RemoveHandler(ProcessQueryMethod)
	b.mu.Unlock()
}

func (b *processBridge) handleLaunch(call *core.HostCall) {
	request, err := decodeProcessLaunchRequest(call.Data)
	if err != nil {
		call.Reject(processHostError(ProcessInvalidRequestCode, "invalid process request"))
		return
	}
	if !b.open() {
		call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
		return
	}
	go b.launch(request, call)
}

func (b *processBridge) launch(request processLaunchRequest, call *core.HostCall) {
	if !processSupported() {
		call.Reject(processHostError(ProcessUnsupportedCode, "process launch is not supported on this platform"))
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
		return
	}
	if b.active >= processMaxActive {
		b.mu.Unlock()
		call.Reject(processHostError(ProcessLimitCode, "too many processes"))
		return
	}
	process, ok := b.allowed[request.ProcessID]
	root, life := b.root, b.life
	if ok {
		b.active++
		b.starts.Add(1)
	}
	b.mu.Unlock()
	if !ok {
		call.Reject(processHostError(ProcessNotFoundCode, "process was not declared"))
		return
	}
	reserved := true
	defer func() {
		if reserved {
			b.mu.Lock()
			b.active--
			b.mu.Unlock()
			b.starts.Done()
		}
	}()
	if err := life.Err(); err != nil {
		call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
		return
	}
	confirmCtx, cancel := context.WithTimeout(life, processMaxWait)
	allowed := b.gate.allow(confirmCtx, ProcessLaunchMethod)
	cancel()
	if !allowed {
		call.Reject(processHostError("EACCES", "process permission denied"))
		return
	}
	if err := install.VerifyProcess(life, root, process); err != nil {
		call.Reject(processHostError(ProcessFailedCode, "process could not be verified"))
		return
	}

	executable := filepath.Join(root, filepath.FromSlash(process.Path))
	workingDirectory := root
	if process.WorkingDirectory != "" {
		workingDirectory = filepath.Join(root, filepath.FromSlash(process.WorkingDirectory))
	}
	command := exec.CommandContext(life, executable, request.Args...)
	configureProcess(command)
	command.Dir = workingDirectory
	command.Env = safeProcessEnvironment()
	command.WaitDelay = time.Second
	command.Stdin = nil
	command.Stdout = io.Discard
	command.Stderr = io.Discard
	if err := command.Start(); err != nil {
		call.Reject(processHostError(ProcessFailedCode, "process could not be started"))
		return
	}
	managed := &managedProcess{cmd: command, done: make(chan struct{})}
	for {
		id, err := newProcessHandleID()
		if err != nil {
			_ = command.Process.Kill()
			_ = command.Wait()
			call.Reject(processHostError(ProcessFailedCode, "process could not be registered"))
			return
		}
		managed.id = id
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			_ = command.Process.Kill()
			_ = command.Wait()
			call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
			return
		}
		if _, exists := b.processes[managed.id]; !exists {
			b.processes[managed.id] = managed
			reserved = false
			b.starts.Done()
			b.mu.Unlock()
			break
		}
		b.mu.Unlock()
	}
	go b.waitForExit(managed)
	call.Resolve(processLaunchResponse{Version: ProcessVersion, ProcessID: managed.id, PID: command.Process.Pid})
}

func (b *processBridge) handleWait(call *core.HostCall) {
	request, err := decodeProcessWaitRequest(call.Data)
	if err != nil {
		call.Reject(processHostError(ProcessInvalidRequestCode, "invalid process request"))
		return
	}
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
		return
	}
	managed := b.processes[request.ProcessID]
	life := b.life
	if managed != nil && b.waiters >= processMaxWaiters {
		b.mu.Unlock()
		call.Reject(processHostError(ProcessLimitCode, "too many process wait requests"))
		return
	}
	if managed != nil {
		b.waiters++
		b.waits.Add(1)
	}
	b.mu.Unlock()
	if managed == nil {
		call.Reject(processHostError(ProcessNotFoundCode, "process was not found"))
		return
	}
	timeout := processMaxWait
	if request.TimeoutMS > 0 {
		timeout = time.Duration(request.TimeoutMS) * time.Millisecond
	}
	go func() {
		defer func() {
			b.mu.Lock()
			b.waiters--
			b.mu.Unlock()
			b.waits.Done()
		}()
		waitContext, cancel := context.WithTimeout(life, timeout)
		defer cancel()
		select {
		case <-managed.done:
			response := managed.result
			b.mu.Lock()
			closed := b.closed
			b.mu.Unlock()
			if closed {
				call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
				return
			}
			call.Resolve(response)
		case <-waitContext.Done():
			if life.Err() != nil {
				call.Reject(processHostError(ProcessClosedCode, "process bridge is closed"))
				return
			}
			call.Reject(processHostError(ProcessTimeoutCode, "process wait timed out"))
		}
	}()
}

func (b *processBridge) waitForExit(process *managedProcess) {
	err := process.cmd.Wait()
	process.result = processWaitResponse{
		Version: ProcessVersion, ProcessID: process.id, Exited: true, ExitCode: -1,
	}
	if process.cmd.ProcessState != nil {
		process.result.ExitCode = process.cmd.ProcessState.ExitCode()
	}
	if err == nil {
		process.result.ExitCode = 0
	}
	b.mu.Lock()
	b.active--
	if !b.closed {
		b.completed = append(b.completed, process.id)
		if len(b.completed) > processMaxResults {
			delete(b.processes, b.completed[0])
			b.completed = b.completed[1:]
		}
	}
	close(process.done)
	b.mu.Unlock()
}

func (b *processBridge) open() bool {
	b.mu.Lock()
	open := !b.closed
	b.mu.Unlock()
	return open
}

// close 先撤销 Host handler，再终止并回收由当前插件实例直接启动的进程。
func (b *processBridge) close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.closed {
		closeDone := b.closeDone
		b.mu.Unlock()
		<-closeDone
		return
	}
	b.closed = true
	b.cancel()
	hosts := make([]*core.Host, 0, len(b.hosts))
	for host := range b.hosts {
		hosts = append(hosts, host)
	}
	b.hosts = make(map[*core.Host]struct{})
	processes := make([]*managedProcess, 0, len(b.processes))
	for _, process := range b.processes {
		processes = append(processes, process)
	}
	b.processes = make(map[string]*managedProcess)
	b.completed, b.allowed, b.root = nil, nil, ""
	for _, host := range hosts {
		host.RemoveHandler(ProcessLaunchMethod)
		host.RemoveHandler(ProcessWaitMethod)
		host.RemoveHandler(ProcessQueryMethod)
	}
	b.mu.Unlock()
	for _, process := range processes {
		if process.cmd.Process != nil {
			_ = process.cmd.Process.Kill()
		}
		<-process.done
	}
	b.starts.Wait()
	b.waits.Wait()
	b.mu.Lock()
	b.completed, b.allowed, b.root = nil, nil, ""
	close(b.closeDone)
	b.mu.Unlock()
}

func processHostError(code, message string) *core.Error {
	return &core.Error{Code: code, Message: message}
}

func decodeProcessLaunchRequest(data any) (processLaunchRequest, error) {
	schema, err := processRequestSchema("launch")
	if err != nil {
		return processLaunchRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return processLaunchRequest{}, ErrProcessInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return processLaunchRequest{}, ErrProcessInvalidRequest
	}
	var request processLaunchRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil {
		return processLaunchRequest{}, ErrProcessInvalidRequest
	}
	var argBytes int
	for _, argument := range request.Args {
		argBytes += len(argument)
		if argBytes > processMaxArgBytes {
			return processLaunchRequest{}, ErrProcessInvalidRequest
		}
	}
	return request, nil
}

func decodeProcessWaitRequest(data any) (processWaitRequest, error) {
	schema, err := processRequestSchema("wait")
	if err != nil {
		return processWaitRequest{}, err
	}
	if err := schema.Validate(data); err != nil {
		return processWaitRequest{}, ErrProcessInvalidRequest
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return processWaitRequest{}, ErrProcessInvalidRequest
	}
	var request processWaitRequest
	if err := json.Unmarshal(encoded, &request, json.RejectUnknownMembers(true)); err != nil {
		return processWaitRequest{}, ErrProcessInvalidRequest
	}
	return request, nil
}

var processSchemas = sync.OnceValues(func() (map[string]*jsonschema.Resolved, error) {
	version := &jsonschema.Schema{Type: "integer", Enum: []any{ProcessVersion}}
	processID := &jsonschema.Schema{Type: "string", MinLength: jsonschema.Ptr(1), MaxLength: jsonschema.Ptr(64), Pattern: `^[a-z][a-z0-9_-]{0,63}$`}
	processHandleID := &jsonschema.Schema{Type: "string", Pattern: `^proc_[A-Z2-7]{26}$`}
	launch, err := (&jsonschema.Schema{
		Type: "object", Properties: map[string]*jsonschema.Schema{
			"version": version, "processId": processID,
			"args": {Type: "array", MaxItems: jsonschema.Ptr(processMaxArgs), Items: &jsonschema.Schema{Type: "string", MaxLength: jsonschema.Ptr(processMaxArgSize), Pattern: `^[^\x00]*$`}},
		}, Required: []string{"version", "processId"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	wait, err := (&jsonschema.Schema{
		Type: "object", Properties: map[string]*jsonschema.Schema{
			"version": version, "processId": processHandleID, "timeoutMs": {Type: "integer", Minimum: jsonschema.Ptr(float64(0)), Maximum: jsonschema.Ptr(float64(processMaxWait / time.Millisecond))},
		}, Required: []string{"version", "processId"}, AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
	if err != nil {
		return nil, err
	}
	return map[string]*jsonschema.Resolved{"launch": launch, "wait": wait}, nil
})

func processRequestSchema(method string) (*jsonschema.Resolved, error) {
	schemas, err := processSchemas()
	if err != nil {
		return nil, fmt.Errorf("process: resolve schema: %w", err)
	}
	schema := schemas[method]
	if schema == nil {
		return nil, ErrProcessInvalidRequest
	}
	return schema, nil
}

// newProcessHandleID 生成固定长度、不可预测的宿主进程登记 ID。
func newProcessHandleID() (string, error) {
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", fmt.Errorf("process: generate handle: %w", err)
	}
	return "proc_" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(random[:]), nil
}

func safeProcessEnvironment() []string {
	allowed := map[string]struct{}{
		"PATH": {}, "PATHEXT": {}, "SYSTEMROOT": {}, "WINDIR": {},
		"TEMP": {}, "TMP": {},
	}
	environment := make([]string, 0, len(allowed))
	for _, entry := range os.Environ() {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, ok := allowed[strings.ToUpper(key)]; ok {
			environment = append(environment, entry)
		}
	}
	return environment
}
