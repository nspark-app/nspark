//go:build windows

// hotkey-holder 只供隔离集成测试使用，在独立进程持有或探测一个 Windows 全局快捷键。
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"

	"golang.org/x/sys/windows"
)

// main 保持注册和注销在同一系统线程；关闭标准输入即释放，不创建窗口或监听键盘内容。
func main() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run 仅接受测试指定的模式与数值参数，不读取用户配置或其他应用数据。
func run(args []string) error {
	if len(args) != 3 || (args[0] != "hold" && args[0] != "probe") {
		return fmt.Errorf("expected hold/probe and numeric modifiers/key")
	}
	mods, err := strconv.ParseUint(args[1], 0, 32)
	if err != nil {
		return fmt.Errorf("invalid modifiers")
	}
	key, err := strconv.ParseUint(args[2], 0, 8)
	if err != nil {
		return fmt.Errorf("invalid virtual key")
	}
	user32 := windows.NewLazySystemDLL("user32.dll")
	register := user32.NewProc("RegisterHotKey")
	unregister := user32.NewProc("UnregisterHotKey")
	const id, noRepeat = 0xBFFD, 0x4000
	result, _, callErr := register.Call(0, id, uintptr(mods)|noRepeat, uintptr(key))
	if result == 0 {
		if callErr == windows.ERROR_HOTKEY_ALREADY_REGISTERED {
			fmt.Fprintln(os.Stdout, "taken")
			return nil
		}
		return fmt.Errorf("RegisterHotKey failed: %w", callErr)
	}
	defer unregister.Call(0, id)
	if args[0] == "probe" {
		fmt.Fprintln(os.Stdout, "free")
		return nil
	}
	fmt.Fprintln(os.Stdout, "held")
	// 保留注册直至父测试关闭管道；父测试也设置进程超时，异常退出由 OS 释放注册。
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		return fmt.Errorf("read release signal: %w", err)
	}
	return nil
}
