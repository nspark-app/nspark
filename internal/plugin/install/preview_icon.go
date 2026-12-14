package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/image/draw"
)

// 预览图标的首发边界。
//
// 这些数值只约束一次预览图像的解码与输出，不是对整个插件包恶意内容的
// 安全保证：包内其他文件仍由归档预检和清单规则处理。
const (
	// maxIconInputBytes 是允许读取的图标文件字节上限（1 MiB）。
	maxIconInputBytes = 1 << 20
	// maxIconOutputBytes 是重新编码的 PNG 字节上限（1 MiB），不含 base64 开销。
	maxIconOutputBytes = 1 << 20
	// maxIconSide 是图像单边像素上限。
	maxIconSide = 2048
	// maxIconPixels 是图像总像素上限（1048576）。
	maxIconPixels = 1 << 20

	// iconDataURIPrefix 是重新编码后 PNG 的 data URI 前缀。
	iconDataURIPrefix = "data:image/png;base64,"
)

var (
	// errIconTooLarge 表示图标输入、像素或输出超过本模块的工程边界。
	errIconTooLarge = errors.New("install: icon exceeds size limit")
	// errIconUnsafe 表示图标路径含链接、重解析点或不是普通文件。
	errIconUnsafe = errors.New("install: icon path is not a safe regular file")
	// errIconUnsupported 表示图标不是受支持的 PNG/JPEG 图像。
	errIconUnsupported = errors.New("install: unsupported icon image")
)

// loadPreviewIcon 从本次暂存目录安全读取清单图标并生成 data URI。
//
// 未声明图标、图标缺失、损坏或不受支持时返回空字符串，让 UI 使用本地通用
// 图标；这些情况不会阻止合法安装。context 取消是操作取消，会原样传播，
// 不会被静默降级为空图标。
func loadPreviewIcon(ctx context.Context, prepared *Prepared) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if prepared == nil {
		return "", nil
	}

	value := prepared.Manifest()
	if value.Icon == "" {
		return "", nil
	}
	dir := prepared.Directory()
	if dir == "" {
		return "", nil
	}

	data, err := readIconData(ctx, dir, value.Icon)
	if err != nil {
		// 取消必须显式返回；其余图标异常回退为空 URI，供 UI 使用通用图标。
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}

		return "", nil
	}

	uri, err := encodeIconDataURI(ctx, data)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}

		return "", nil
	}

	return uri, nil
}

// readIconData 通过暂存目录的 os.Root 有界读取图标文件。
//
// 路径逐段使用 Lstat 并检查 Windows 重解析点，拒绝符号链接、junction 和
// 其他重解析点；只接受普通非空文件。真实读取使用带额外一字节的 LimitReader，
// 防止声明大小与实际内容不一致时读出超过上限的内容。调用方信任暂存目录由
// 宿主创建，但这里仍不跟随任何链接逃逸。
func readIconData(ctx context.Context, dir, icon string) (_ []byte, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	local, err := localizeResource(icon)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", errIconUnsafe, icon, err)
	}

	// 暂存根自身也不能是链接或重解析点。
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || iconPathUnsafe(info) {
		return nil, fmt.Errorf("%w: %q is not a real directory", errIconUnsafe, dir)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := root.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close icon root: %w", err))
		}
	}()

	last, err := statIconSegments(root, local)
	if err != nil {
		return nil, err
	}
	if last.Size() <= 0 || last.Size() > maxIconInputBytes {
		return nil, fmt.Errorf("%w: %d bytes", errIconTooLarge, last.Size())
	}

	file, err := root.Open(local)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := file.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close icon file: %w", err))
		}
	}()

	// 以实际句柄元数据再约束一次，避免 Lstat 与实际文件不一致。
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || iconPathUnsafe(opened) {
		return nil, fmt.Errorf("%w: icon handle is not a regular file", errIconUnsafe)
	}
	if opened.Size() <= 0 || opened.Size() > maxIconInputBytes {
		return nil, fmt.Errorf("%w: handle size %d", errIconTooLarge, opened.Size())
	}

	data, err := io.ReadAll(io.LimitReader(file, maxIconInputBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxIconInputBytes {
		return nil, fmt.Errorf("%w: read %d bytes", errIconTooLarge, len(data))
	}
	if int64(len(data)) != opened.Size() {
		return nil, fmt.Errorf("%w: icon size changed during read", errIconUnsafe)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return data, nil
}

// statIconSegments 逐段检查图标路径并返回最终文件信息。
func statIconSegments(root *os.Root, local string) (os.FileInfo, error) {
	parts := strings.Split(local, string(filepath.Separator))
	accumulated := ""

	var last os.FileInfo
	for i, part := range parts {
		if part == "" {
			return nil, fmt.Errorf("%w: %q", errIconUnsafe, local)
		}
		accumulated = filepath.Join(accumulated, part)

		info, err := root.Lstat(accumulated)
		if err != nil {
			return nil, err
		}
		// 直接使用 os.Root 取得的属性，覆盖 ModeSymlink 之外的 junction。
		if iconPathUnsafe(info) {
			return nil, fmt.Errorf("%w: %q", errIconUnsafe, accumulated)
		}

		if i == len(parts)-1 {
			if !info.Mode().IsRegular() {
				return nil, fmt.Errorf("%w: %q is not a regular file", errIconUnsafe, accumulated)
			}
			last = info

			continue
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%w: %q is not a directory", errIconUnsafe, accumulated)
		}
	}
	if last == nil {
		return nil, fmt.Errorf("%w: %q", errIconUnsafe, local)
	}

	return last, nil
}

// encodeIconDataURI 校验图像边界并把图标重新编码为内存 PNG data URI。
//
// 只接受 PNG/JPEG：先用 DecodeConfig 约束上下边界，再完整解码并重新编码，
// 因此不会透传原始字节，也不解析 SVG、外部 URL 或执行任何内容。输出超过
// 1 MiB 时视为不可用，由调用方回退到通用图标。
func encodeIconDataURI(ctx context.Context, data []byte) (string, error) {
	return encodeIconAtSize(ctx, data, maxIconSide)
}

// encodeIconAtSize 在受限解码后、PNG 编码前缩小图标，保留宽高比和透明度。
func encodeIconAtSize(ctx context.Context, data []byte, side int) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errIconUnsupported, err)
	}
	if format != "png" && format != "jpeg" {
		return "", fmt.Errorf("%w: %q", errIconUnsupported, format)
	}
	if config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxIconSide || config.Height > maxIconSide {
		return "", fmt.Errorf("%w: %dx%d", errIconTooLarge, config.Width, config.Height)
	}
	if pixels := int64(config.Width) * int64(config.Height); pixels > maxIconPixels {
		return "", fmt.Errorf("%w: %d pixels", errIconTooLarge, pixels)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	decoded, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return "", fmt.Errorf("%w: %w", errIconUnsupported, err)
	}
	if decodedFormat != format {
		return "", fmt.Errorf("%w: %q decoded as %q", errIconUnsupported, format, decodedFormat)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if longest := max(config.Width, config.Height); longest > side {
		width := max(1, (config.Width*side+longest/2)/longest)
		height := max(1, (config.Height*side+longest/2)/longest)
		scaled := image.NewRGBA(image.Rect(0, 0, width, height))
		draw.CatmullRom.Scale(scaled, scaled.Bounds(), decoded, decoded.Bounds(), draw.Src, nil)
		decoded = scaled
		if err := ctx.Err(); err != nil {
			return "", err
		}
	}

	// 用有上限的 Writer 阻止异常图像在编码阶段无界占用内存。
	output := cappedBuffer{limit: maxIconOutputBytes}
	encoder := png.Encoder{CompressionLevel: png.DefaultCompression}
	if err := encoder.Encode(&output, decoded); err != nil {
		if errors.Is(err, errIconTooLarge) {
			return "", err
		}

		return "", fmt.Errorf("%w: %w", errIconUnsupported, err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	// PNG 已被 Writer 限制为 1 MiB；base64 的固定编码开销不计入 PNG 限额。
	return iconDataURIPrefix + base64.StdEncoding.EncodeToString(output.buf.Bytes()), nil
}

// cappedBuffer 是带字节上限的内存缓冲区。
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

// Write 在超过上限时返回 errIconTooLarge，避免编码器继续写入。
func (w *cappedBuffer) Write(p []byte) (int, error) {
	if w.buf.Len()+len(p) > w.limit {
		return 0, errIconTooLarge
	}

	return w.buf.Write(p)
}
