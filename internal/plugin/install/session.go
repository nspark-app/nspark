package install

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

var (
	// ErrNilStore 表示调用方没有提供安装 Store。
	ErrNilStore = errors.New("install: nil store")
	// ErrSessionClosed 表示会话已关闭、正在关闭或已不可再确认。
	ErrSessionClosed = errors.New("install: session is closed")
	// ErrSessionSpent 表示本次会话的确认已经尝试且未成功，不自动重新提交。
	ErrSessionSpent = errors.New("install: session confirmation already attempted")
)

// Preview 是一次安装会话的只读预览快照。
//
// Manifest、Source 与 Current 都是深复制，调用方修改返回的切片不会影响
// 会话或 Store。Current 为 nil 表示首次安装；否则它是预览时的当前记录，
// 其 TransactionID 就是确认时固定的 expected ID。SourceChanged 只表示记录
// 的来源种类或文件名的变化，不证明下载发布者身份发生了变化。
type Preview struct {
	Manifest      manifest.Manifest
	Source        catalog.Source
	Current       *catalog.Record
	SourceChanged bool
	IconDataURI   string
}

// Clone 返回预览的深复制。
func (p Preview) Clone() Preview {
	p.Manifest = p.Manifest.Clone()
	if p.Current != nil {
		current := p.Current.Clone()
		p.Current = &current
	}

	return p
}

// Session 是一次本地安装的同步会话。
//
// 它独占本次 Prepared 的暂存目录，并在预览时固定 expected transaction ID；
// 本身不创建后台 goroutine、定时器或窗口，也不授予能力。Confirm 与 Close
// 通过单令牌 channel 串行：等待令牌的 Confirm 可以按调用方 context 取消，
// 已进入 Store.Commit 的操作不会被其他等待者的取消中断。状态仅由短 mutex
// 保护，且不跨磁盘 I/O 持有。
type Session struct {
	store    *Store
	prepared *Prepared
	preview  Preview
	expected string

	// lifecycle 是容量为 1 的串行令牌；Confirm 与 Close 必须持有它才能
	// 操作 Prepared 或 Store。
	lifecycle chan struct{}

	mu sync.Mutex
	// attempted 表示已经尝试过一次实际提交；失败后不自动重新 Commit。
	attempted bool
	// confirmed 表示提交点已经到达，重复 Confirm 返回原结果。
	confirmed bool
	// closing 表示 Close 已经开始；即使清理失败也不允许再 Confirm。
	closing bool
	// closed 表示 Close 已成功完成。
	closed bool
	// migration 是本会话创建的数据代次；关闭会话时必须一并释放写入屏障。
	migration  *pluginstorage.DataMigration
	result     CommitResult
	confirmErr error
}

// PrepareSession 准备一次安装会话并生成预览。
//
// 包准备完全复用 Store.Prepare 的锁、限额与暂存协议；来源固定为本地包文件
// 名，不保存完整路径。首次安装把 expected transaction ID 固定为空，更新则
// 固定预览时当前记录的 ID，确认时不会再次读取最新值。图标读取失败只会让
// IconDataURI 为空，不阻止合法安装；但 context 取消是操作取消，会返回错误
// 并回收本次暂存。若准备失败且清理也失败，返回不可确认的非 nil Session 和
// 错误；调用方必须保留该 Session 供 Close 重试，不能展示为成功预览。
func PrepareSession(ctx context.Context, store *Store, filename string, policy Policy) (*Session, error) {
	return prepareSessionWithIcon(ctx, store, filename, policy, loadPreviewIcon)
}

// prepareSessionWithIcon 只为本次调用注入图标读取步骤，不修改包级状态。
func prepareSessionWithIcon(ctx context.Context, store *Store, filename string, policy Policy,
	loadIcon func(context.Context, *Prepared) (string, error),
) (*Session, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if store == nil {
		return nil, ErrNilStore
	}

	// Store.Prepare 已校验文件、限额、清单与兼容性，并建立独占暂存目录。
	prepared, err := store.Prepare(ctx, filename, policy)
	if err != nil {
		if prepared == nil {
			return nil, err
		}
		// 尚未完成准备的资源只允许重试清理，不生成预览，也不读取图标。
		return &Session{
			store: store, prepared: prepared, closing: true,
			lifecycle: make(chan struct{}, 1),
		}, err
	}

	preview := Preview{
		Manifest: prepared.Manifest(),
		// 来源只登记本地包文件名，不保存或显示完整源路径。
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: filepath.Base(filename)},
	}
	if current, ok := store.Lookup(preview.Manifest.ID); ok {
		record := current.Clone()
		preview.Current = &record
		preview.SourceChanged = record.Source.Kind != preview.Source.Kind ||
			record.Source.Name != preview.Source.Name
	}

	expected := ""
	if preview.Current != nil {
		expected = preview.Current.TransactionID
	}
	// 先建立资源 owner：后续步骤失败且清理失败时仍可交回重试句柄。
	session := &Session{
		store:     store,
		prepared:  prepared,
		preview:   preview,
		expected:  expected,
		lifecycle: make(chan struct{}, 1),
	}

	iconURI, iconErr := loadIcon(ctx, prepared)
	if err := errors.Join(iconErr, ctx.Err()); err != nil {
		if closeErr := session.Close(); closeErr != nil {
			return session, errors.Join(err, closeErr)
		}

		return nil, err
	}
	session.preview.IconDataURI = iconURI

	return session, nil
}

// Preview 返回预览的深复制；关闭后仍可读取已固定的元数据。
func (s *Session) Preview() Preview {
	if s == nil {
		return Preview{}
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	return s.preview.Clone()
}

// ReadCandidateBundle 让受控迁移运行时读取当前会话独占的候选包。
// 它不把候选内容登记为已安装版本；调用方仍须通过 Confirm 或
// ConfirmWithDataMigration 完成安装提交。
func (s *Session) ReadCandidateBundle(ctx context.Context, policy BundlePolicy) (CandidateBundle, error) {
	if s == nil {
		return CandidateBundle{}, ErrSessionClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.acquire(ctx); err != nil {
		return CandidateBundle{}, err
	}
	defer s.release()
	s.mu.Lock()
	prepared := s.prepared
	closed := s.closed || s.closing
	s.mu.Unlock()
	if closed || prepared == nil {
		return CandidateBundle{}, ErrSessionClosed
	}

	return prepared.ReadCandidateBundle(ctx, policy)
}

// PrepareDataMigration 为预览中的更新创建并绑定数据临时代次。
// 首次安装、schema 未升级或当前记录已变化时拒绝创建迁移对象。
func (s *Session) PrepareDataMigration(ctx context.Context) (*pluginstorage.DataMigration, error) {
	if s == nil {
		return nil, ErrSessionClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := s.acquire(ctx); err != nil {
		return nil, err
	}
	defer s.release()
	s.mu.Lock()
	if s.closed || s.closing || s.migration != nil || s.preview.Current == nil {
		s.mu.Unlock()
		return nil, ErrDataMigrationUnavailable
	}
	preview := s.preview.Clone()
	s.mu.Unlock()
	plan, err := manifest.PlanMigration(preview.Current.Manifest, preview.Manifest)
	if err != nil {
		return nil, err
	}
	if !plan.Required {
		return nil, ErrDataMigrationUnavailable
	}
	migration, err := s.store.PrepareDataMigration(ctx, preview.Manifest.ID, preview.Current.TransactionID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.closed || s.closing || s.migration != nil {
		s.mu.Unlock()
		return migration, errors.Join(ErrSessionClosed, migration.Close())
	}
	s.migration = migration
	s.mu.Unlock()

	return migration, nil
}

// Confirm 使用预览时固定的 expected ID 提交本次 Prepared。
//
// 同一个会话最多执行一次实际提交：成功（包括 Committed=true 且收尾报错）
// 后重复调用返回原结果与原错误；失败后重复调用返回 ErrSessionSpent，并保留
// 原错误供 errors.Is/As 判断，不会再次调用 Store.Commit。等待生命周期令牌
// 时可以被 ctx 取消；取消只结束本次等待，不影响其他正在执行的确认。
func (s *Session) Confirm(ctx context.Context) (CommitResult, error) {
	return s.confirm(ctx, nil)
}

// ConfirmWithDataMigration 提交候选代码与已绑定的数据代次。
// migration 必须由 PrepareDataMigration 返回；调用方不得交给另一个会话。
func (s *Session) ConfirmWithDataMigration(ctx context.Context, migration *pluginstorage.DataMigration) (CommitResult, error) {
	if s == nil {
		return CommitResult{}, ErrSessionClosed
	}
	s.mu.Lock()
	owned := s.migration == migration && migration != nil
	s.mu.Unlock()
	if !owned {
		return CommitResult{}, ErrDataMigrationUnavailable
	}

	return s.confirm(ctx, migration)
}

func (s *Session) confirm(ctx context.Context, migration *pluginstorage.DataMigration) (CommitResult, error) {
	if s == nil {
		return CommitResult{}, ErrSessionClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}

	if err := s.acquire(ctx); err != nil {
		return CommitResult{}, err
	}
	defer s.release()
	// 取消可能与令牌就绪同时发生；真正提交前再次检查，不消耗该会话。
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}

	s.mu.Lock()
	switch {
	case s.closed || s.closing:
		s.mu.Unlock()

		return CommitResult{}, ErrSessionClosed
	case migration == nil && s.migration != nil:
		s.mu.Unlock()

		return CommitResult{}, ErrDataMigrationUnavailable
	case s.confirmed:
		result := s.result
		result.Record = result.Record.Clone()
		err := s.confirmErr
		s.mu.Unlock()

		return result, err
	case s.attempted:
		err := ErrSessionSpent
		if s.confirmErr != nil {
			err = errors.Join(ErrSessionSpent, s.confirmErr)
		}
		s.mu.Unlock()

		return CommitResult{}, err
	}

	prepared := s.prepared
	expected := s.expected
	// 先标记已尝试，避免任何失败路径给同一会话留下重新提交的机会。
	s.attempted = true
	s.mu.Unlock()

	var result CommitResult
	var err error
	if migration == nil {
		result, err = s.store.Commit(ctx, prepared, expected)
	} else {
		result, err = s.store.CommitWithDataMigration(ctx, prepared, expected, migration)
	}

	s.mu.Lock()
	if migration != nil && result.Committed {
		s.migration = nil
	}
	s.confirmErr = err
	if result.Committed {
		s.confirmed = true
		s.result = result
	}
	s.mu.Unlock()

	// 返回给调用方的记录与会话缓存互不共享切片。
	result.Record = result.Record.Clone()

	return result, err
}

// Close 释放本次会话；成功后可重复调用。
//
// 未提交时只删除本会话的暂存目录；提交后或状态不确定时 Prepared 已不再
// 持有可删除的暂存，Close 是幂等无操作，不会删除版本或事务证据。清理失败
// 时保留 Prepared 与暂存所有权，调用方可以再次 Close 重试。
func (s *Session) Close() error {
	if s == nil {
		return nil
	}

	// Close 没有 context，阻塞等待正在执行的 Confirm 结束，保证串行。
	s.lifecycle <- struct{}{}
	defer s.release()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()

		return nil
	}
	s.closing = true
	prepared := s.prepared
	migration := s.migration
	s.mu.Unlock()

	if migration != nil {
		if err := migration.Close(); err != nil {
			return err
		}
	}

	if prepared != nil {
		if err := prepared.Close(); err != nil {
			// 保留所有权和暂存目录，允许调用方重试 Close。
			return err
		}
	}

	s.mu.Lock()
	s.closed = true
	s.prepared = nil
	s.mu.Unlock()

	return nil
}

// acquire 取得可取消的生命周期令牌。
func (s *Session) acquire(ctx context.Context) error {
	select {
	case s.lifecycle <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release 归还生命周期令牌。
func (s *Session) release() {
	<-s.lifecycle
}
