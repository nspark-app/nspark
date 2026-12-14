package app

import (
	"bytes"
	"context"
	"image/png"
	"io"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"
	"golang.org/x/image/bmp"
)

// pasteClipboard 使用粘贴时刻的快照，不受自动粘贴时间窗口影响，也不重新读取系统剪贴板。
func (h *launcherHost) pasteClipboard(event core.PasteEvent) {
	switch {
	case len(event.URIs) > 0:
		h.readClipboardFiles(h.beginClipboardRead(), event.URIs)
	case len(event.Files) > 0:
		for _, file := range event.Files {
			if strings.HasPrefix(file.MIME, "image/") {
				h.readClipboardImage(h.beginClipboardRead(), file.Data)
				return
			}
		}
	case strings.TrimSpace(event.Text) != "":
		h.dynamicSearch.SetQuery("")
		h.setClipboardContext(launcherClipboard{Text: event.Text})
	}
}

// beginClipboardRead 先撤下旧结果，防止快速按 Enter 打开上一批内容。
// 请求属于本次唤起，主题变化重建输入框时仍可完成，隐藏、取消或新粘贴立即使它失效。
func (h *launcherHost) beginClipboardRead() context.Context {
	h.dynamicSearch.SetQuery("")
	h.setClipboardContext(launcherClipboard{Pending: true})
	return h.beginClipboardRequest()
}

func (h *launcherHost) beginClipboardRequest() context.Context {
	if h.cancelClipboard != nil {
		h.cancelClipboard()
	}
	var ctx context.Context
	h.cx.Run(func() { ctx, h.cancelClipboard = context.WithCancel(h.cx.Context()) })
	return ctx
}

func (h *launcherHost) readClipboardFiles(ctx context.Context, uris []string) {
	selection := slices.Clone(uris)
	go func() {
		files := clipboardFiles(ctx, selection)
		h.publishClipboard(ctx, launcherClipboard{Files: files})
	}()
}

func (h *launcherHost) readClipboardImage(ctx context.Context, data []byte) {
	if len(data) == 0 || len(data) > core.MaxClipboardImage {
		h.setClipboardContext(launcherClipboard{})
		return
	}
	snapshot := slices.Clone(data)
	go func() {
		// 解码器可能仍在处理上一张大图，只允许一张图片持有解码缓冲。
		select {
		case h.clipboardImageSlot <- struct{}{}:
			defer func() { <-h.clipboardImageSlot }()
		case <-ctx.Done():
			return
		}
		imagePNG := clipboardPNG(ctx, snapshot)
		h.publishClipboard(ctx, launcherClipboard{ImagePNG: imagePNG})
	}()
}

func (h *launcherHost) publishClipboard(ctx context.Context, snapshot launcherClipboard) {
	if ctx.Err() != nil {
		return
	}
	h.cx.Post(func() {
		if ctx.Err() == nil {
			h.setClipboardContext(snapshot)
		}
	})
}

type clipboardPNGWriter struct {
	ctx  context.Context
	data bytes.Buffer
}

func (writer *clipboardPNGWriter) Write(chunk []byte) (int, error) {
	if err := writer.ctx.Err(); err != nil {
		return 0, err
	}
	if len(chunk) > core.MaxClipboardImage-writer.data.Len() {
		return 0, io.ErrShortWrite
	}
	return writer.data.Write(chunk)
}

// Windows 粘贴事件提供 PNG 或由 DIB 封装的 BMP，插件入口统一接收 PNG。
// 字节沿用 NSGo 的剪贴板上限，像素采用本地解码保护值，先检查尺寸再分配像素缓冲。
func clipboardPNG(ctx context.Context, data []byte) []byte {
	const maxPixels = 1 << 24
	if ctx.Err() != nil || len(data) > core.MaxClipboardImage {
		return nil
	}
	bitmap := bytes.HasPrefix(data, []byte("BM"))
	decodeConfig := png.DecodeConfig
	if bitmap {
		decodeConfig = bmp.DecodeConfig
	}
	config, err := decodeConfig(bytes.NewReader(data))
	if err != nil || config.Width <= 0 || config.Height <= 0 || config.Width > maxPixels/config.Height {
		return nil
	}
	if !bitmap {
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			return nil
		}
		return data
	}
	pixels, err := bmp.Decode(bytes.NewReader(data))
	if err != nil || ctx.Err() != nil {
		return nil
	}
	output := clipboardPNGWriter{ctx: ctx}
	if err := png.Encode(&output, pixels); err != nil {
		return nil
	}
	return output.data.Bytes()
}
