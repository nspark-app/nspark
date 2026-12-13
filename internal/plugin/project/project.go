// Package project 创建最小 NSpark 插件项目，并把本地项目打包成 .nspp。
//
// 本包只处理开发者本地目录：创建默认无能力或按权限选择的 TSX 项目，读取根
// manifest.json，用 NSGo v0.5.0 的公开 tsx/bundler 编译源入口，显式收集
// 图标与资源，最后复用正式 install.Prepare 复核并发布专用 ZIP 包。
//
// 本包不执行源 JS、bundle 或辅助程序，不运行 npm / shell，不联网，也不
// 生成签名、manifest.files 或逐文件哈希。项目读取通过 os.Root 约束并逐段
// 拒绝链接，但这只是路径与读取边界，不是 OS 沙箱，也不对抗同一用户的并发
// 篡改。
package project

import (
	"errors"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// SupportedNSGoVersion 是本轮创建与打包工具实际使用的 NSGo 编译器版本。
//
// 项目清单中的 runtime.nsgo 必须与该版本一致；不能用旧版本配置伪装成使用
// 旧编译器，也不在本轮加载其他 NSGo 版本。
const SupportedNSGoVersion = "0.5.0"

// SupportedHostAPIVersion 是本轮打包工具向正式 install.Prepare 声明的宿主版本。
//
// 该值只用于本地开发校验，不表示公开 Host API 已发布；图形宿主当前同样使用 1。
const SupportedHostAPIVersion uint32 = 1

// DefaultSource 是打包时未显式指定 -source 时的规范源入口。
const DefaultSource = "src/main.tsx"

// defaultEntry 是模板清单声明的编译后入口文件名。
const defaultEntry = "bundle.js"

// 编译读取的固定边界。
//
// 这些限制只约束本次编译对项目源文件的读取，不是插件包配额；编译前、读取
// 过程和编译后都会检查取消，但公开编译器没有 context 参数，无法强制打断
// 纯 CPU 编译阶段。
const (
	maxCompileFileBytes  int64 = 4 << 20  // 4 MiB
	maxCompileTotalBytes int64 = 32 << 20 // 32 MiB
	maxCompileReads            = 4096
)

// CreateOptions 是创建最小项目所需的显式参数。
//
// 本包不隐式补全版本、Host API 或 NSGo 版本；调用方（CLI）必须给出这些值。
// Category 是可选分类；空值保持未分类，模板默认值由调用方提供。
type CreateOptions struct {
	ID             string
	Name           string
	Version        string
	Category       string
	Example        string
	HostAPIVersion uint32
	NSGoVersion    string
}

// PackOptions 是一次本地打包的外部输入。
//
// Source 为空时使用 DefaultSource。Resources 只包含调用方显式声明的根内
// 规范相对路径；目录会被递归收集。Policy 同时用于资源/归档限额和正式
// install.Prepare 的兼容性检查。
type PackOptions struct {
	Source    string
	Resources []string
	Policy    install.Policy
}

var (
	// ErrInvalidOptions 表示创建参数无法生成合法清单。
	ErrInvalidOptions = errors.New("project: invalid options")
	// ErrInvalidTarget 表示目标目录、父目录或项目根不合法。
	ErrInvalidTarget = errors.New("project: invalid target directory")
	// ErrTargetExists 表示创建目标已存在，本包不会覆盖或接管。
	ErrTargetExists = errors.New("project: target directory already exists")
	// ErrUnsupportedNSGo 表示清单或创建参数要求的 NSGo 版本不是本轮编译器版本。
	ErrUnsupportedNSGo = errors.New("project: unsupported nsgo compiler version")
	// ErrInvalidSource 表示源入口缺失、不是普通文件或路径不规范。
	ErrInvalidSource = errors.New("project: invalid source entry")
	// ErrInvalidResource 表示资源路径不规范、缺失或不是可收集的文件/目录。
	ErrInvalidResource = errors.New("project: invalid resource")
	// ErrMissingResource 表示显式资源在项目根内不存在。
	ErrMissingResource = errors.New("project: resource not found")
	// ErrUnsafePath 表示逐段路径检查发现链接、非普通文件或越界路径。
	ErrUnsafePath = errors.New("project: unsafe path")
	// ErrUnsafeResource 表示资源路径逐段检查发现链接或特殊文件。
	ErrUnsafeResource = errors.New("project: unsafe resource")
	// ErrResourceConflict 表示资源与生成清单/bundle、大小写或文件-子路径冲突。
	ErrResourceConflict = errors.New("project: resource conflict")
	// ErrUnsupportedManifest 表示根清单无法解析或不符合暂行格式。
	ErrUnsupportedManifest = errors.New("project: unsupported manifest")
	// ErrInvalidOutput 表示输出路径、扩展名或父目录不合法。
	ErrInvalidOutput = errors.New("project: invalid output")
	// ErrInvalidPolicy 表示调用方没有提供完整的正数限额。
	ErrInvalidPolicy = errors.New("project: invalid policy")
	// ErrLimitExceeded 表示项目读取、资源或输出归档超过调用方限额。
	ErrLimitExceeded = errors.New("project: limit exceeded")
	// ErrCompile 表示 TSX 编译失败或编译结果为空。
	ErrCompile = errors.New("project: tsx compilation failed")
	// ErrVerify 表示生成的包未通过正式 install.Prepare 复核。
	ErrVerify = errors.New("project: package verification failed")
	// ErrCleanup 表示本次目录或部分输出清理失败。
	ErrCleanup = errors.New("project: cleanup failed")
)

// createManifest 生成模板清单并交给 manifest.Parse 复核。
//
// 复用现有 schema 与语义检查，不另写清单规则；返回值是独立解析结果。
func createManifest(options CreateOptions, example projectExample) ([]byte, manifest.Manifest, error) {
	if options.NSGoVersion != SupportedNSGoVersion {
		return nil, manifest.Manifest{}, fmtUnsupportedNSGo(options.NSGoVersion)
	}

	m := manifest.Manifest{
		Format:         manifest.Format,
		FormatVersion:  manifest.FormatVersion,
		Target:         manifest.Target,
		ID:             options.ID,
		Name:           options.Name,
		Version:        options.Version,
		Category:       options.Category,
		Entry:          defaultEntry,
		HostAPIVersion: options.HostAPIVersion,
		Runtime:        manifest.Runtime{NSGo: options.NSGoVersion},
	}
	if example.permission != "" {
		m.Capabilities = []string{example.permission}
	}

	data, err := marshalManifest(m)
	if err != nil {
		return nil, manifest.Manifest{}, fmtInvalidOptions(err)
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return nil, manifest.Manifest{}, fmtInvalidOptions(err)
	}

	return data, parsed, nil
}
