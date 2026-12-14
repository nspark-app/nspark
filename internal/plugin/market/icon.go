package market

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/url"

	"golang.org/x/image/draw"
)

const (
	maxMarketIconBytes  = 1 << 20
	maxMarketIconSide   = 2048
	maxMarketIconPixels = 1 << 20
	marketIconSide      = 128
)

// LoadIcon 只读取目录图标并返回规范 PNG data URI，不将远程地址交给原生解码器。
// 输入字节、解码像素与输出边长均有界；不支持的格式由界面回退至内置图标。
func (client *Client) LoadIcon(ctx context.Context, endpoint string) (string, error) {
	if client == nil {
		return "", fmt.Errorf("%w: icon client is unavailable", ErrFetch)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%w: %w", ErrFetch, err)
	}
	if err := validateMarketIconEndpoint(endpoint); err != nil {
		return "", err
	}

	// 只为图标复制标准 HTTP 客户端，重定向不能绕过端点边界，也不改变目录/资产请求策略。
	iconClient := &Client{HTTPClient: client.HTTPClient, RequestTimeout: client.RequestTimeout, Now: client.Now}
	if original, ok := client.httpClient().(*http.Client); ok {
		checked := *original
		checked.CheckRedirect = func(request *http.Request, via []*http.Request) error {
			if err := validateMarketIconEndpoint(request.URL.String()); err != nil {
				return err
			}
			if original.CheckRedirect != nil {
				return original.CheckRedirect(request, via)
			}
			if len(via) >= 10 {
				return fmt.Errorf("%w: too many icon redirects", ErrFetch)
			}
			return nil
		}
		iconClient.HTTPClient = &checked
	}
	response, err := iconClient.doGet(ctx, endpoint, "image/png,image/jpeg")
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrFetch, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: icon status %d", ErrFetch, response.StatusCode)
	}
	if response.ContentLength > maxMarketIconBytes {
		return "", fmt.Errorf("%w: icon exceeds %d bytes", ErrFetch, maxMarketIconBytes)
	}
	data, err := readLimitedContext(ctx, response.Body, maxMarketIconBytes)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrFetch, err)
	}
	return normalizeMarketIcon(ctx, data)
}

// validateMarketIconEndpoint 保留 HTTPS/回环 HTTP 规则，拒绝缺少主机和含凭据的地址。
func validateMarketIconEndpoint(endpoint string) error {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.User != nil || parsed.Hostname() == "" {
		return fmt.Errorf("%w: invalid icon endpoint", ErrFetch)
	}
	if err := validateEndpoint(endpoint); err != nil {
		return fmt.Errorf("%w: invalid icon endpoint", ErrFetch)
	}
	return nil
}

// readLimitedContext 沿用有限读取，在每次读取前后检查取消；底层 HTTP 读取也受请求时限约束。
func readLimitedContext(ctx context.Context, reader io.Reader, limit int64) ([]byte, error) {
	return readLimited(&marketIconContextReader{ctx: ctx, reader: reader}, limit)
}

type marketIconContextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (reader *marketIconContextReader) Read(data []byte) (int, error) {
	if err := reader.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := reader.reader.Read(data)
	if contextErr := reader.ctx.Err(); contextErr != nil {
		return n, contextErr
	}
	return n, err
}

func normalizeMarketIcon(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	config, format, err := image.DecodeConfig(&marketIconContextReader{ctx: ctx, reader: bytes.NewReader(data)})
	if contextErr := ctx.Err(); contextErr != nil {
		return "", contextErr
	}
	if err != nil || (format != "png" && format != "jpeg") {
		return "", fmt.Errorf("%w: unsupported icon", ErrFetch)
	}
	invalidSides := config.Width <= 0 || config.Height <= 0 ||
		config.Width > maxMarketIconSide || config.Height > maxMarketIconSide
	// 先检查边长，再用除法检查像素，避免恶意头部触发整数乘法溢出。
	if invalidSides || config.Width > maxMarketIconPixels/config.Height {
		return "", fmt.Errorf("%w: icon dimensions exceed limits", ErrFetch)
	}
	decoded, _, err := image.Decode(&marketIconContextReader{ctx: ctx, reader: bytes.NewReader(data)})
	if contextErr := ctx.Err(); contextErr != nil {
		return "", contextErr
	}
	if err != nil {
		return "", fmt.Errorf("%w: invalid icon", ErrFetch)
	}
	width, height := config.Width, config.Height
	if longest := max(width, height); longest > marketIconSide {
		width = max(1, (width*marketIconSide+longest/2)/longest)
		height = max(1, (height*marketIconSide+longest/2)/longest)
	}
	scaled := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(scaled, scaled.Bounds(), decoded, decoded.Bounds(), draw.Src, nil)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, scaled); err != nil {
		return "", fmt.Errorf("%w: encode icon: %w", ErrFetch, err)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(encoded.Bytes()), nil
}
