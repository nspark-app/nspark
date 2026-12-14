package installflow

import (
	"context"
	"reflect"
	"slices"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// Uninstall 非阻塞请求移除明确选定的完整插件记录。
// 只接收稳定详情或缺失资源恢复页的明确选择，目录复核、提交与清理由唯一 worker 完成。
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
	recovering := p.state.Phase == Unavailable && p.store == nil && p.missingResource != nil
	if p.state.Phase == Unavailable {
		if !recovering {
			p.mu.Unlock()
			return ErrUnavailable
		}
		if !reflect.DeepEqual(expected, p.missingResource.Record()) {
			p.mu.Unlock()
			return install.ErrTransactionConflict
		}
	}
	if p.snapshotLeases > 0 {
		p.mu.Unlock()

		return ErrBusy
	}
	stable := p.state.Phase == Idle || p.state.Phase == Complete || recovering
	hasPreview := p.session != nil || p.state.Preview != nil
	if !stable || p.pending || hasPreview {
		p.mu.Unlock()

		return ErrBusy
	}
	if p.store == nil && !recovering {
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
		p.state.Phase = p.uninstallReturnPhase()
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
		p.state.Phase = p.uninstallReturnPhase()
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

// 恢复页取消或失败时没有完整清单，不能发布空闲快照。调用方持有 mu。
func (p *Installer) uninstallReturnPhase() Phase {
	if p.store == nil {
		return Unavailable
	}
	return Idle
}

// handleUninstall 复用单 worker 的操作 context，不创建安装会话或执行插件。
func (p *Installer) handleUninstall(ctx context.Context, expected catalog.Record, deleteData bool) {
	// 接收时已立即标记忙碌；worker 登记 active context 后再发布操作开始快照。
	p.publishState()
	result, err := p.uninstallStore(ctx, expected, deleteData)
	var cleanupMessage string
	if err == nil && result.Committed {
		cleanupMessage, err = p.retryUninstallCleanup(ctx)
	}
	p.finishUninstalled(expected, result, err, deleteData, cleanupMessage)
}

func (p *Installer) uninstallStore(ctx context.Context, expected catalog.Record, deleteData bool) (install.UninstallResult, error) {
	if p.missingResource != nil {
		result, err := p.missingResource.Uninstall(ctx, deleteData)
		if err != nil || !result.Committed {
			return result, err
		}
		// 完整重开后才能公布剩余清单并继续清理，可能还有其他插件缺失资源。
		return result, p.ensureStore(ctx)
	}
	if p.options.HostCleanup.ClearLegacyStorage == nil && p.options.HostCleanup.ResetGrants == nil {
		return p.store.UninstallWithData(ctx, expected, deleteData)
	}

	return p.store.UninstallWithHostCleanup(ctx, expected, deleteData)
}

// finishUninstalled 按真实提交点合并结果；已提交时记录必须从展示快照移除。
func (p *Installer) finishUninstalled(
	expected catalog.Record,
	result install.UninstallResult,
	err error,
	deleteData bool,
	cleanupMessage string,
) {
	p.mu.Lock()
	p.state.Phase = p.uninstallReturnPhase()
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
	}
	if err != nil {
		message, isError, blocked := uninstallFailureState(err)
		if result.Committed && p.store == nil && p.missingResource != nil && p.missingResource.Record().Manifest.ID != expected.Manifest.ID {
			message, isError, blocked = MessageUninstallMoreMissing, true, false
		} else if result.Committed {
			// 提交后清理失败优先于底层取消或期限；收尾失败保守阻断到重启复核。
			message, isError, blocked = MessageUninstallFinalize, true, true
		}
		p.state.Message = message
		p.state.Error = isError
		p.state.RecoveryRequired = p.state.RecoveryRequired || blocked
		p.blocked = p.blocked || blocked
	} else if cleanupMessage != "" {
		p.state.Message = cleanupMessage
		p.state.Error = true
	}
	// 完成结果和 Revision 必须在释放接收锁前一起捕获，不能让后续请求清空确认。
	p.state.Revision++
	if result.Committed && p.store != nil {
		p.state.uninstallRevision = p.state.Revision
	}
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
