package installflow

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// SnapshotLease 固定一次已经完成初始化的本地安装清单，并在租约存活期间
// 阻止会改变清单的安装器动作。它不持有磁盘句柄，调用方必须及时 Close。
type SnapshotLease struct {
	installer *Installer
	records   []catalog.Record
	once      sync.Once
	closed    bool
}

// AcquireSnapshot 在安装器空闲且已成功读取安装根后取得稳定快照。
// 未完成初始化、安装器忙碌或需要恢复时不会把未知状态当成空清单。
func (p *Installer) AcquireSnapshot() (*SnapshotLease, error) {
	if p == nil {
		return nil, ErrUnavailable
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.baseCtx.Err(); err != nil {
		return nil, err
	}
	if p.closed || p.state.Phase == Closed || p.options.OpenStore == nil {
		return nil, ErrUnavailable
	}
	if p.blocked || p.state.RecoveryRequired || p.state.Phase == Unavailable {
		return nil, ErrUnavailable
	}
	if p.pending || p.activeCancel != nil || p.session != nil || p.state.Busy() ||
		(p.state.Phase != Idle && p.state.Phase != Complete) || p.store == nil || p.snapshotLeases > 0 {
		return nil, ErrBusy
	}
	records := cloneSnapshotRecords(p.state.Records)
	p.snapshotLeases++
	return &SnapshotLease{installer: p, records: records}, nil
}

// Records 返回安装清单的独立副本；租约关闭后仍可安全使用已经返回的副本。
func (lease *SnapshotLease) Records() []catalog.Record {
	if lease == nil {
		return nil
	}
	return cloneSnapshotRecords(lease.records)
}

// CurrentRecords 返回租约期间安装器已确认的最新清单，用于本地应用后创建检查点。
func (lease *SnapshotLease) CurrentRecords() []catalog.Record {
	if lease == nil || lease.installer == nil {
		return nil
	}
	lease.installer.mu.Lock()
	defer lease.installer.mu.Unlock()
	return cloneSnapshotRecords(lease.installer.state.Records)
}

// SetEnabledAndWait 修改已有插件的启用意图，并等待安装器发布确认结果。
func (lease *SnapshotLease) SetEnabledAndWait(ctx context.Context, expected catalog.Record, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if lease == nil || lease.installer == nil {
		return ErrUnavailable
	}
	initial := lease.installer.Snapshot()
	for _, record := range initial.Records {
		if record.Manifest.ID != expected.Manifest.ID {
			continue
		}
		currentData, currentErr := catalog.Encode(record)
		expectedData, expectedErr := catalog.Encode(expected)
		if currentErr != nil || expectedErr != nil || !bytes.Equal(currentData, expectedData) {
			return install.ErrTransactionConflict
		}
		if record.Enabled == enabled && !initial.Busy() {
			return nil
		}
	}
	initialRevision := initial.Revision
	if err := lease.SetEnabled(expected, enabled); err != nil {
		return err
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		state := lease.installer.Snapshot()
		if !state.Busy() && (state.Phase == Closed || state.Phase == Unavailable || state.RecoveryRequired || state.Error) {
			return ErrUnavailable
		}
		if state.Revision <= initialRevision {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-ticker.C:
				continue
			}
		}
		found := false
		for _, record := range state.Records {
			if record.Manifest.ID != expected.Manifest.ID {
				continue
			}
			found = true
			if record.Enabled == enabled && !state.Busy() {
				return nil
			}
		}
		if !found && !state.Busy() {
			return ErrUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

// Close 释放安装清单编辑屏障，允许后续安装器动作继续受理。
func (lease *SnapshotLease) Close() {
	if lease == nil {
		return
	}
	lease.once.Do(func() {
		if lease.installer == nil {
			return
		}
		lease.installer.mu.Lock()
		lease.closed = true
		if lease.installer.snapshotLeases > 0 {
			lease.installer.snapshotLeases--
		}
		lease.installer.mu.Unlock()
	})
}

func cloneSnapshotRecords(records []catalog.Record) []catalog.Record {
	cloned := make([]catalog.Record, len(records))
	for index, record := range records {
		cloned[index] = record.Clone()
	}
	return cloned
}
