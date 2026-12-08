package installflow

import (
	"context"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// Uninstall 非阻塞请求移除明确选定的完整插件记录。
// 只接收已打开 Store 的稳定详情动作；目录身份、提交与清理仍由唯一 worker 完成。
//
// beforeSubmit 仅在请求确定可受理、worker 取得处理权之前同步调用，用于先
// 关闭同一插件的运行会话；请求被拒绝时不会调用。回调运行在安装器锁内，
// 不得回调本安装器。
func (p *Installer) Uninstall(expected catalog.Record, beforeSubmit func()) error {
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
		kind:     pluginWorkerCommandUninstall,
		expected: expected.Clone(),
		epoch:    p.cancelEpoch,
	}
	// 在同一把锁内入单槽并预留状态；worker 尚不能开始，调用线程不访问磁盘。
	select {
	case p.commands <- command:
		p.pending = true
		p.state.EnabledResult = nil
		p.state.Phase = Removing
		p.state.Message = MessageUninstalling
		p.state.Error = false
		p.state.Revision++
		// worker 已可读取命令，但访问 Store 前还要取得本锁；关闭会话先于文件移除。
		if beforeSubmit != nil {
			beforeSubmit()
		}
		snapshot := p.state.Clone()
		publish := p.publish
		p.mu.Unlock()
		if publish != nil {
			publish(snapshot)
		}

		return nil
	default:
		p.mu.Unlock()

		return ErrBusy
	}
}

// handleUninstall 复用单 worker 的操作 context，不创建安装会话或执行插件。
func (p *Installer) handleUninstall(ctx context.Context, expected catalog.Record) {
	// 接收时已立即标记忙碌；worker 登记 active context 后再发布操作开始快照。
	p.publishState()
	result, err := p.store.Uninstall(ctx, expected)
	p.finishUninstalled(expected, result, err)
}

// finishUninstalled 按真实提交点合并结果；已提交时记录必须从展示快照移除。
func (p *Installer) finishUninstalled(expected catalog.Record, result install.UninstallResult, err error) {
	p.mu.Lock()
	p.state.Phase = Idle
	p.state.EnabledResult = nil
	p.pending = false
	p.state.Message = ""
	if result.Committed {
		p.state.Records = slices.DeleteFunc(p.state.Records, func(record catalog.Record) bool {
			return record.Manifest.ID == expected.Manifest.ID
		})
		p.state.Message = MessageUninstalled
		p.state.Error = false
	}
	if err != nil {
		message, isError, blocked := uninstallFailureState(err)
		if result.Committed {
			// 提交后清理失败优先于底层取消或期限；收尾失败保守阻断到重启复核。
			message, isError, blocked = MessageUninstallFinalize, true, true
		}
		p.state.Message = message
		p.state.Error = isError
		p.state.RecoveryRequired = p.state.RecoveryRequired || blocked
		p.blocked = p.blocked || blocked
	}
	// 完成结果和 Revision 必须在释放接收锁前一起捕获，不能让后续请求清空确认。
	p.state.Revision++
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()
	if publish != nil {
		publish(snapshot)
	}
}
