package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// maxResourceReadBytes 沿用已安装入口的单文件工程上界（128 MiB），不是运行时配额。
	maxResourceReadBytes = maxBundleReadBytes
	// maxResourcePathLength 与清单包内路径上界一致，按 Unicode 码点而非字节计数。
	maxResourcePathLength = 1024
)

var (
	// ErrInvalidResourcePolicy 表示资源只读策略没有给出有效的显式字节上限。
	ErrInvalidResourcePolicy = errors.New("install: invalid resource read policy")
	// ErrInvalidResourcePath 表示请求不是规范的包内相对文件路径。
	ErrInvalidResourcePath = errors.New("install: invalid resource path")
	// ErrMissingResource 表示固定版本内没有请求的资源文件。
	ErrMissingResource = errors.New("install: resource is missing")
	// ErrInvalidResource 表示资源不是安全普通文件，或读取期间大小改变。
	ErrInvalidResource = errors.New("install: invalid resource")
	// ErrResourceTooLarge 表示资源超过调用方给出的只读字节上限。
	ErrResourceTooLarge = errors.New("install: resource exceeds byte limit")
)

// ResourcePolicy 是一次固定已安装版本资源读取的显式策略；不提供默认策略。
// Host 只用于实际清单的兼容性复核，能力支持和 Enabled 均不代表用户授权。
type ResourcePolicy struct {
	// ManifestBytes 必须为正数，且不超过 Store 的元数据工程上界（1 MiB）。
	ManifestBytes int64
	// ResourceBytes 必须为正数，且不超过单文件工程上界（128 MiB）。
	ResourceBytes int64
	// Host 是调用方声明的真实宿主兼容性信息。
	Host manifest.Host
}

// Resource 是绑定固定已提交版本的资源字节，不持有文件句柄或运行时资源。
// Record 为深复制，Path 保留规范请求路径，Data 为本次读取独立持有的字节。
type Resource struct {
	Record catalog.Record
	Path   string
	Data   []byte
}

// ReadResource 只读调用方选定的已启用事务版本内的普通文件，允许二进制和空文件。
// resourcePath 是包内规范相对路径，不是 URI；不清理路径，也不做百分号或 URL 解码。
// 本方法复用 ReadBundle 的版本、清单、兼容性及图标复核，但不读取或执行入口；
// 成功不证明入口可运行或资源可信，也不构成授权或 OS 沙箱。任何错误均返回零 Resource。
func (s *Store) ReadResource(ctx context.Context, id, expectedTransactionID, resourcePath string,
	policy ResourcePolicy) (Resource, error) {
	return s.readResource(ctx, id, expectedTransactionID, resourcePath, policy, readResourceFile)
}

// readResource 仅在资源文件读取边界注入替代实现，便于确定性复核读取后状态变化。
func (s *Store) readResource(ctx context.Context, id, expectedTransactionID, resourcePath string,
	policy ResourcePolicy,
	readFile func(context.Context, *os.Root, string, int64, error, error, error) ([]byte, error)) (Resource, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return Resource{}, ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Resource{}, err
	}
	if err := validateResourcePolicy(policy); err != nil {
		return Resource{}, err
	}
	if err := validateResourcePath(resourcePath); err != nil {
		return Resource{}, err
	}

	var resource Resource
	err := s.withInstalledVersion(ctx, id, expectedTransactionID, installedVersionPolicy{
		manifestBytes: policy.ManifestBytes,
		host:          policy.Host,
	}, func(versionRoot *os.Root, record catalog.Record) error {
		data, err := readFile(ctx, versionRoot, resourcePath, policy.ResourceBytes,
			ErrMissingResource, ErrInvalidResource, ErrResourceTooLarge)
		if err != nil {
			return err
		}
		resource = Resource{Record: record.Clone(), Path: resourcePath, Data: slices.Clone(data)}

		return nil
	})
	if err != nil {
		return Resource{}, err
	}

	return resource, nil
}

// resolveResourcePolicySchema 只构建并解析一次资源只读策略 schema。
var resolveResourcePolicySchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return resourcePolicySchema().Resolve(nil)
})

// resourcePolicySchema 声明正数和上界，同时保证额外一字节不会溢出。
func resourcePolicySchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"ManifestBytes": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0),
				Maximum: jsonschema.Ptr(float64(maxMetadataFileBytes)),
			},
			"ResourceBytes": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0),
				Maximum: jsonschema.Ptr(float64(maxResourceReadBytes)),
			},
		},
		Required:             []string{"ManifestBytes", "ResourceBytes"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// validateResourcePolicy 沿用既有校验库，不把 Host 兼容性误作策略授权。
func validateResourcePolicy(policy ResourcePolicy) error {
	resolved, err := resolveResourcePolicySchema()
	if err != nil {
		return fmt.Errorf("%w: resolve schema: %w", ErrInvalidResourcePolicy, err)
	}
	if err := resolved.Validate(map[string]any{
		"ManifestBytes": policy.ManifestBytes,
		"ResourceBytes": policy.ResourceBytes,
	}); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidResourcePolicy, err)
	}

	return nil
}

// validateResourcePath 复用归档的 Windows 安全规则，并拒绝任何规范化改写。
func validateResourcePath(resourcePath string) error {
	if utf8.RuneCountInString(resourcePath) > maxResourcePathLength {
		return fmt.Errorf("%w: path exceeds %d unicode characters", ErrInvalidResourcePath, maxResourcePathLength)
	}
	canonical, err := archive.NormalizePath(resourcePath)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidResourcePath, err)
	}
	if canonical != resourcePath {
		return fmt.Errorf("%w: %q is not a canonical file path", ErrInvalidResourcePath, resourcePath)
	}

	return nil
}

// readResourceFile 只放宽空文件要求，路径与句柄检查和有界读取沿用入口实现。
func readResourceFile(ctx context.Context, root *os.Root, logical string, limit int64,
	missing, invalid, tooLarge error) ([]byte, error) {
	return readVersionFile(ctx, root, logical, limit, missing, invalid, tooLarge, true)
}
