package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// LoadInstalledIcon 只读完整 expected 记录绑定的静态图标，允许已禁用插件展示图标。
// 路径只取自当前 Catalog；不读取入口、不检查运行能力、不更改 Enabled，也不授予权限。
// 与安装、恢复、关闭共用可取消的串行令牌，读取前后复核完整 current 和事务身份。
// PNG/JPEG 的输入、像素、输出限额及 PNG 重编码沿用预览图标边界；失败不返回 URI。
// 这些检查不消除同一用户的 TOCTOU、硬链接或原地篡改，也不是 OS 沙箱。
func (s *Store) LoadInstalledIcon(ctx context.Context, expected catalog.Record) (string, error) {
	return s.loadInstalledIcon(ctx, expected, readInstalledIcon)
}

// LoadInstalledThumbnail 用于启动器等小图场景，与原图共用事务、路径和解码检查。
func (s *Store) LoadInstalledThumbnail(ctx context.Context, expected catalog.Record) (string, error) {
	return s.loadInstalledIcon(ctx, expected, func(ctx context.Context, root *os.Root, icon string) (string, error) {
		return readInstalledIconAtSize(ctx, root, icon, 128)
	})
}

// loadInstalledIcon 在同一事务内读取图标，回调借用的版本根在返回前关闭。
func (s *Store) loadInstalledIcon(
	ctx context.Context,
	expected catalog.Record,
	read func(context.Context, *os.Root, string) (string, error),
) (string, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return "", ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.TODO()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	canonical, err := canonicalRecord(expected)
	if err != nil {
		return "", err
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := s.checkWritable(); err != nil {
		return "", err
	}
	if s.root == nil {
		return "", ErrStoreClosed
	}

	// 绝不把调用方的 Directory/Icon 当作安装根路径；先与已验证的真实记录完整比较。
	record, ok := s.Lookup(canonical.Manifest.ID)
	if !ok {
		return "", ErrPluginNotInstalled
	}
	if !reflect.DeepEqual(record, canonical) {
		return "", ErrTransactionConflict
	}
	if err := checkBundleRoot(ctx, s.rootPath); err != nil {
		return "", err
	}
	if _, err := s.requireCurrent(ctx, record); err != nil {
		return "", err
	}

	uri, err := s.inspectInstalledIcon(ctx, record, read)
	if err != nil {
		return "", err
	}
	if _, err := s.requireCurrent(ctx, record); err != nil {
		return "", err
	}
	current, ok := s.Lookup(record.Manifest.ID)
	if !ok || !reflect.DeepEqual(current, record) {
		return "", ErrTransactionConflict
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	return uri, nil
}

// inspectInstalledIcon 只复核版本路径、静态清单与图标，不解析或检查入口和运行能力。
func (s *Store) inspectInstalledIcon(ctx context.Context, record catalog.Record,
	read func(context.Context, *os.Root, string) (string, error),
) (uri string, retErr error) {
	expectedDirectory, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return "", err
	}
	if record.Directory != expectedDirectory {
		return "", ErrInvalidMetadata
	}
	if err := checkBundleDirectories(ctx, s.root, record.Directory); err != nil {
		return "", err
	}
	local, err := localizeLogical(record.Directory)
	if err != nil {
		return "", err
	}
	versionRoot, err := s.root.OpenRoot(local)
	if err != nil {
		return "", fmt.Errorf("install: open installed icon version: %w", err)
	}
	defer func() {
		if err := versionRoot.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close installed icon version: %w", err))
		}
		if retErr != nil {
			uri = ""
		}
	}()
	opened, err := versionRoot.Stat(".")
	if err != nil {
		return "", fmt.Errorf("install: stat installed icon version: %w", err)
	}
	if !opened.IsDir() || iconPathUnsafe(opened) {
		return "", ErrUnsafeMetadata
	}

	data, err := readBundleFile(ctx, versionRoot, manifest.Filename, maxMetadataFileBytes,
		ErrMissingManifest, manifest.ErrInvalidManifest, ErrMetadataLimit)
	if err != nil {
		return "", err
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(parsed, record.Manifest) {
		return "", ErrManifestMismatch
	}
	if parsed.Icon == "" {
		return "", ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	return read(ctx, versionRoot, parsed.Icon)
}

// readInstalledIcon 复用预览的逐段路径/重解析点检查与图像重编码，不透传原始字节。
// 版本根由 Store 锁定；普通文件句柄在解码之前关闭，任何读取/关闭错误均拒绝展示。
func readInstalledIcon(ctx context.Context, root *os.Root, icon string) (string, error) {
	return readInstalledIconAtSize(ctx, root, icon, maxIconSide)
}

func readInstalledIconAtSize(ctx context.Context, root *os.Root, icon string, side int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// 再用既有归档路径规则拒绝 Windows 设备名等仅 Localize 不能覆盖的形态。
	if err := validateResourcePath(icon); err != nil {
		return "", fmt.Errorf("%w: %w", errIconUnsafe, err)
	}
	data, err := readBundleFile(
		ctx,
		root,
		icon,
		maxIconInputBytes,
		ErrMissingIcon,
		errIconUnsafe,
		errIconTooLarge,
	)
	if err != nil {
		return "", fmt.Errorf("install: read installed icon: %w", err)
	}
	uri, err := encodeIconAtSize(ctx, data, side)
	if err != nil {
		return "", fmt.Errorf("install: encode installed icon: %w", err)
	}

	return uri, nil
}
