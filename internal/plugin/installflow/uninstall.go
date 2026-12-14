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
// beforeSubmit 在请求已原子预留、命令尚未交给 worker 时于锁外同步调用，用于
// 关闭同一插件的运行会话；请求被拒绝时不会调用。回调可以安全调用本安装器
// 的公开方法，但必须接受回调期间取消会让本次卸载作废。
func (p *Installer) Uninstall(expected catalog.Record, beforeSubmit func()) error {
	return p.UninstallWithData(expected, false, beforeSubmit)
}

// UninstallWithData 与 Uninstall 相同，但在卸载提交成功后按 deleteData 决定是否
// 同时删除该插件的持久化数据。数据删除发生在卸载提交之后：卸载失败时不删数据，
// 卸载已提交但数据删除失败时插件已移除、数据目录保留并可重试，绝不因删数据而
// 回滚一个已经移除的插件。
func (p *Installer) UninstallWithData(expected catalog.Record, deleteData bool, beforeSubmit func()) error {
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
		kind:       pluginWorkerCommandUninstall,
		expected:   expected.Clone(),
		deleteData: deleteData,
		epoch:      p.cancelEpoch,
	}
	// 先在锁内预留单槽并发布开始状态；命令尚未发送，worker 无法先访问文件。
	p.pending = true
	p.state.EnabledResult = nil
	p.state.Phase = Removing
	p.state.Message = MessageUninstalling
	p.state.Error = false
	p.state.Revision++
	snapshot := p.state.Clone()
	publish := p.publish
	p.mu.Unlock()
	if publish != nil {
		publish(snapshot)
	}

	// 关闭宿主会话不得持有安装器锁：图线程清理可能在回调中重入本安装器。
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
		// 回调期间用户取消：释放预留，不把旧代次命令交给 worker。
		p.pending = false
		p.state.Phase = Idle
		p.state.Message = MessageUninstallCanceled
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
	// 预留期间没有其他动作能占满单槽；default 仍作为防御性回滚。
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

// handleUninstall 复用单 worker 的操作 context，不创建安装会话或执行插件。
func (p *Installer) handleUninstall(ctx context.Context, expected catalog.Record, deleteData bool) {
	// 接收时已立即标记忙碌；worker 登记 active context 后再发布操作开始快照。
	p.publishState()
	result, err := p.store.Uninstall(ctx, expected)
	var dataErr, tempErr error
	if err == nil && result.Committed {
		// 临时数据与持久化数据分开：卸载始终清理临时目录，持久化数据仅在显式
		// 选择时删除，且两者都在卸载提交后执行，避免“数据丢了、插件还在”。
		tempErr = p.removePluginTemp(ctx, expected.Manifest.ID)
		if deleteData {
			dataErr = p.removePluginData(ctx, expected.Manifest.ID)
		}
	}
	p.finishUninstalled(expected, result, err, deleteData, dataErr, tempErr)
}

// finishUninstalled 按真实提交点合并结果；已提交时记录必须从展示快照移除。
func (p *Installer) finishUninstalled(
	expected catalog.Record,
	result install.UninstallResult,
	err error,
	deleteData bool,
	dataErr, tempErr error,
) {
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
		if deleteData {
			p.state.Message = MessageUninstalledDataCleared
		}
		p.state.Error = false
		pending := uninstallCleanupPending{data: deleteData && dataErr != nil, temp: tempErr != nil}
		if pending.data || pending.temp {
			if p.uninstallCleanup == nil {
				p.uninstallCleanup = make(map[string]uninstallCleanupPending)
			}
			p.uninstallCleanup[expected.Manifest.ID] = pending
		}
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
	} else if dataErr != nil {
		// 插件文件已移除但数据目录未删干净：不阻塞后续安装，仅如实提示可重试。
		p.state.Message = MessageUninstallDataFailed
		p.state.Error = true
	} else if tempErr != nil {
		// 临时数据清理失败不影响持久化数据与后续安装，如实提示即可。
		p.state.Message = MessageUninstallTempFailed
		p.state.Error = true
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

func (p *Installer) removePluginData(ctx context.Context, id string) error {
	if p.removePluginDataForTest != nil {
		return p.removePluginDataForTest(ctx, id)
	}
	return p.store.RemovePluginData(ctx, id)
}

func (p *Installer) removePluginTemp(ctx context.Context, id string) error {
	if p.removePluginTempForTest != nil {
		return p.removePluginTempForTest(ctx, id)
	}
	return p.store.RemovePluginTemp(ctx, id)
}
