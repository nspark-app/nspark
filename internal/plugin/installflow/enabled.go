package installflow

import (
	"context"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// SetEnabled 非阻塞请求将明确选定的完整记录设为指定启用状态，不按最新记录反转。
// 只接收已打开 Store 的稳定详情动作；磁盘复核与写入仍由唯一 worker 完成。
func (p *Installer) SetEnabled(expected catalog.Record, enabled bool) error {
	return p.setEnabled(expected, enabled, nil)
}

// SetEnabled 在同步预览持有的清单租约内修改已存在插件的启用意图。
// 租约仍阻止卸载、刷新和其它未经同步流程授权的清单变化。
func (lease *SnapshotLease) SetEnabled(expected catalog.Record, enabled bool) error {
	if lease == nil || lease.installer == nil {
		return ErrUnavailable
	}
	return lease.installer.setEnabled(expected, enabled, lease)
}

func (p *Installer) setEnabled(expected catalog.Record, enabled bool, lease *SnapshotLease) error {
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
	if p.snapshotLeases > 0 && (lease == nil || lease.installer != p || lease.closed) {
		p.mu.Unlock()

		return ErrBusy
	}
	stable := p.state.Phase == Idle || p.state.Phase == Complete
	hasPreview := p.session != nil || p.state.Preview != nil
	busy := p.pending || hasPreview
	if !stable || busy {
		p.mu.Unlock()

		return ErrBusy
	}
	if p.store == nil {
		p.mu.Unlock()

		return ErrUnavailable
	}

	command := pluginWorkerCommand{
		kind:     pluginWorkerCommandSetEnabled,
		expected: expected.Clone(),
		enabled:  enabled,
		epoch:    p.cancelEpoch,
	}
	// 在同一把锁内入单槽并预留状态；worker 尚不能开始，调用线程不访问磁盘。
	select {
	case p.commands <- command:
		p.pending = true
		p.state.EnabledResult = nil
		p.state.Phase = ChangingEnabled
		p.state.Message = MessageEnabledChanging
		p.state.Error = false
		p.state.Revision++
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

// handleSetEnabled 复用单 worker 的操作 context，不打开 Store、不创建会话或执行插件。
func (p *Installer) handleSetEnabled(ctx context.Context, expected catalog.Record, enabled bool) {
	// 接收时已立即标记忙碌；worker 登记 active context 后再发布操作开始快照。
	p.publishState()
	result, err := p.store.SetEnabled(
		ctx,
		expected,
		enabled,
		p.options.Policy.Host,
	)
	p.finishEnabled(result, err)
}

// finishEnabled 按真实发布点合并结果；未确认发布时保留原验证快照。
func (p *Installer) finishEnabled(result install.CommitResult, err error) {
	p.mu.Lock()
	p.state.Phase = Idle
	p.state.EnabledResult = nil
	p.pending = false
	if err == nil || result.Committed {
		// Store 的快照发布失败时可能仍为旧记录；以本次确认记录修正目标，
		// 不读取磁盘重建快照，也不丢掉其它已验证的记录。
		record := result.Record.Clone()
		p.state.EnabledResult = &record
		replaced := false
		for i := range p.state.Records {
			if p.state.Records[i].Manifest.ID == record.Manifest.ID {
				p.state.Records[i] = record.Clone()
				replaced = true

				break
			}
		}
		if !replaced {
			p.state.Records = append(p.state.Records, record.Clone())
		}
		p.state.Message = MessageDisabled
		if record.Enabled {
			p.state.Message = MessageEnabled
		}
		p.state.Error = false
	}
	if err != nil {
		message, isError, blocked := enabledFailureState(err)
		if result.Committed {
			// 发布优先于底层取消、期限等原因；收尾失败可保守阻断到重启复核。
			message, isError, blocked = MessageEnabledFinalize, true, true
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
