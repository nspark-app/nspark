package installflow

import (
	"context"
	"errors"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// ClearData 非阻塞请求清除指定插件的持久化数据，不卸载安装文件。
//
// 预留请求后、命令入队前同步执行 beforeSubmit，用于先结束该插件的运行会话。
// worker 在清理前核对内存与磁盘记录，记录已被替换或移除时返回冲突。
func (p *Installer) ClearData(expected catalog.Record, beforeSubmit func()) error {
	p.mu.Lock()
	if p.closed || p.state.Phase == Closed {
		p.mu.Unlock()

		return install.ErrStoreClosed
	}
	if err := p.baseCtx.Err(); err != nil {
		p.mu.Unlock()

		return err
	}
	if p.blocked || p.state.RecoveryRequired {
		p.mu.Unlock()

		return install.ErrNeedsRecovery
	}
	if p.state.Phase == Unavailable {
		p.mu.Unlock()

		return ErrUnavailable
	}
	if p.snapshotLeases > 0 {
		p.mu.Unlock()

		return ErrBusy
	}
	stable := p.state.Phase == Idle || p.state.Phase == Complete
	hasPreview := p.session != nil || p.state.Preview != nil
	if !stable || p.pending || hasPreview {
		p.mu.Unlock()

		return ErrBusy
	}
	if p.store == nil {
		p.mu.Unlock()

		return ErrUnavailable
	}

	command := pluginWorkerCommand{
		kind:     pluginWorkerCommandClearData,
		expected: expected.Clone(),
		epoch:    p.cancelEpoch,
	}
	p.pending = true
	p.state.EnabledResult = nil
	p.state.Phase = ClearingData
	p.state.Message = MessageDataClearing
	p.state.Error = false
	p.state.Revision++
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()
	if publish != nil {
		publish(snapshot)
	}

	if beforeSubmit != nil {
		beforeSubmit()
	}

	p.mu.Lock()
	if p.closed {
		p.pending = false
		p.mu.Unlock()

		return install.ErrStoreClosed
	}
	if command.epoch != p.cancelEpoch {
		p.pending = false
		p.state.Phase = Idle
		p.state.Message = MessageDataClearCanceled
		p.state.Error = false
		p.state.Revision++
		snapshot := p.state.Clone()
		publish := p.publish
		p.mu.Unlock()
		if publish != nil {
			publish(snapshot)
		}

		return context.Canceled
	}
	select {
	case p.commands <- command:
		p.mu.Unlock()

		return nil
	default:
		p.pending = false
		p.state.Phase = Idle
		p.state.Message = ""
		p.state.Error = false
		p.state.Revision++
		snapshot := p.state.Clone()
		publish := p.publish
		p.mu.Unlock()
		if publish != nil {
			publish(snapshot)
		}

		return ErrBusy
	}
}

// handleClearData 在 worker 中复核当前记录后删除该插件的数据目录。
func (p *Installer) handleClearData(ctx context.Context, expected catalog.Record) {
	p.publishState()
	err := p.store.ClearInstalledPluginData(ctx, expected)
	switch {
	case err == nil:
		// 当前数据已经删除，之后的取消或旧分区失败都不能报告为全部取消。
		if clear := p.options.HostCleanup.ClearLegacyStorage; clear != nil && clear(ctx, expected.Manifest.ID) != nil {
			p.finishClearData(MessageDataClearLegacyFailed, true)
			return
		}
		p.finishClearData(MessageDataCleared, false)
	case errors.Is(err, install.ErrTransactionConflict):
		p.finishClearData(MessageDataClearConflict, true)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		p.finishClearData(MessageDataClearCanceled, false)
	default:
		// 底层错误可能含路径，只发布固定文案。
		p.finishClearData(MessageDataClearFailed, true)
	}
}

// finishClearData 释放单槽并发布完成快照；不清空 Records，数据清除不影响安装登记。
func (p *Installer) finishClearData(message string, isError bool) {
	p.mu.Lock()
	p.state.Phase = Idle
	p.state.EnabledResult = nil
	p.pending = false
	p.state.Message = message
	p.state.Error = isError
	p.state.Revision++
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()
	if publish != nil {
		publish(snapshot)
	}
}
