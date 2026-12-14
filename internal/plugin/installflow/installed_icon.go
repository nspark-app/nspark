package installflow

import (
	"context"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// LoadInstalledIcon 借用安装器已打开的 Store，后台读取固定记录的静态 PNG 图标。
// 不隐式打开安装根、不建立 Session，也不为禁用插件放宽入口/运行权限。
// 短锁仅捕获 Store 与取消/期限信息；磁盘串行化由 Store 的可取消令牌负责。
// 调用者取消、安装器关闭或单次操作期限到达均取消读取，失败不返回部分 URI。
func (p *Installer) LoadInstalledIcon(ctx context.Context, expected catalog.Record) (string, error) {
	return p.loadInstalledIcon(ctx, expected, (*install.Store).LoadInstalledIcon)
}

// LoadInstalledThumbnail 与原图使用同一取消和超时策略，最长边为 128 像素。
func (p *Installer) LoadInstalledThumbnail(ctx context.Context, expected catalog.Record) (string, error) {
	return p.loadInstalledIcon(ctx, expected, (*install.Store).LoadInstalledThumbnail)
}

func (p *Installer) loadInstalledIcon(ctx context.Context, expected catalog.Record,
	load func(*install.Store, context.Context, catalog.Record) (string, error),
) (string, error) {
	if p == nil {
		return "", ErrUnavailable
	}
	if ctx == nil {
		ctx = context.TODO()
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	p.mu.Lock()
	store, baseCtx := p.store, p.baseCtx
	unavailable := p.closed || p.blocked || p.state.RecoveryRequired
	timeout := p.operationTimeout
	p.mu.Unlock()
	if unavailable || store == nil || baseCtx == nil {
		return "", ErrUnavailable
	}
	if err := baseCtx.Err(); err != nil {
		return "", err
	}
	if timeout <= 0 {
		timeout = operationTimeoutDefault
	}

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(baseCtx, cancel)
	defer stop()

	uri, err := load(store, requestCtx, expected.Clone())
	if err != nil {
		return "", err
	}
	if err := requestCtx.Err(); err != nil {
		return "", err
	}
	// AfterFunc 的取消通知可以晚到；直接核对宿主 context，不发布关闭后的旧图标。
	if err := baseCtx.Err(); err != nil {
		return "", err
	}

	return uri, nil
}
