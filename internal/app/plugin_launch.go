package app

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// pluginLaunchFiles 从 NSGo 交付的启动参数中筛选本地插件包路径。
//
// NSGo 已移除框架自身 flags，并把本地 file URL 转换为路径；这里不再解释
// URL、事件号或系统文件关联。函数只返回当前存在的普通 .nspark 文件绝对
// 清洁路径，扩展名不区分大小写；flags、目录、缺失文件和其他扩展名忽略。
// 相对路径按启动进程工作目录解析，与 NSGo LaunchFiles 的交付语义一致。
//
// 多个有效包会全部返回，由调用方明确拒绝并提示逐个操作；本函数不静默
// 挑选一个，也不启动进程或注册系统关联。
func pluginLaunchFiles(args []string) []string {
	files := make([]string, 0, len(args))
	for _, arg := range args {
		// 空参数和以 - 开头的 flag 都不是包路径。
		if arg == "" || strings.HasPrefix(arg, "-") {
			continue
		}
		if !strings.EqualFold(filepath.Ext(arg), install.Extension) {
			continue
		}

		absolute, err := filepath.Abs(arg)
		if err != nil {
			continue
		}
		// Lstat 不跟随链接：只有现存的普通文件才算可交付包。
		info, err := os.Lstat(absolute)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}

		files = append(files, absolute)
	}

	return files
}
