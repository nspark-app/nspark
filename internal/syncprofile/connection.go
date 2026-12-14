package syncprofile

import (
	"context"
	"net/http"
	"unicode/utf8"

	"github.com/nspark-dev/nspark/internal/synccredential"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncmerge"
)

// CredentialReader 的正式实现为 synccredential.Store；返回字节由调用方独占。
// 缺失或读取失败绝不降级为无认证请求，错误内容不得携带凭据。
type CredentialReader interface {
	Get(string) ([]byte, error)
}

type ConnectOptions struct {
	Enabled     bool
	Credentials CredentialReader
	Codec       syncflow.CheckpointCodec
	HTTPClient  *http.Client
}

// Connection 只允许对创建时固定的目标操作其配套日志，不接受页面另传 journal。
// 访问凭据在连接存活期间留于传输适配器内；轮换后须重新连接。它不保存同步口令。
// 网络和 KDF 调用须在 UI 图线程外执行，宿主取消任务并 Discard 所有不再使用的计划。
type Connection struct {
	profile *Profile
	client  *syncflow.Client
}

// Connect 要求宿主传入用户明确启用的状态，仅构造连接，不进行网络请求。
// 由 OpenSelected 或 CreateSelected 打开的宿主目标还需通过本机启用标记检查。
func (profile *Profile) Connect(ctx context.Context, options ConnectOptions) (*Connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !options.Enabled {
		return nil, syncflow.ErrDisabled
	}
	if options.Credentials == nil || options.Codec == nil {
		return nil, syncflow.ErrInvalidConfig
	}
	operation, finish, err := profile.beginSync(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	secret, err := options.Credentials.Get(profile.ID())
	defer clear(secret)
	if err != nil || len(secret) == 0 || len(secret) > synccredential.MaxSecretBytes || !utf8.Valid(secret) {
		return nil, ErrCredential
	}
	if err := operation.Err(); err != nil {
		return nil, err
	}
	if err := profile.ctx.Err(); err != nil {
		return nil, err
	}
	remote, err := profile.document.Target.remote(string(secret), options.HTTPClient)
	if err != nil {
		return nil, err
	}
	client, err := syncflow.New(remote, options.Codec)
	if err != nil {
		return nil, err
	}
	return &Connection{profile: profile, client: client}, nil
}

func (connection *Connection) ReadApplied(ctx context.Context, passphrase []byte) (syncflow.AppliedState, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return syncflow.AppliedState{}, err
	}
	defer finish()
	return connection.client.ReadApplied(operation, passphrase, syncflow.AppliedRequest{
		Enabled: true, Journal: connection.profile.journal,
	})
}

// RotatePassphrase 轮换远端密文及本机同步基线的口令；完成前不更新连接或保存口令。
func (connection *Connection) RotatePassphrase(
	ctx context.Context,
	currentPassphrase, nextPassphrase []byte,
) (syncflow.RotationResult, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return syncflow.RotationResult{}, err
	}
	defer finish()
	if connection.profile.journal == nil {
		return syncflow.RotationResult{}, syncflow.ErrInvalidConfig
	}
	return connection.client.RotateRecorded(operation, currentPassphrase, nextPassphrase, connection.profile.journal)
}

// Prepare 的 AppliedRevision 必须由同一连接在捕获本地数据前 ReadApplied 得到。
// 本地编辑锁和系统资源应用仍由宿主负责，不因目标固定而自动获得配置事务。
func (connection *Connection) Prepare(
	ctx context.Context,
	passphrase []byte,
	request syncflow.RecordedRequest,
) (*Plan, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	plan, err := connection.client.PrepareRecorded(operation, passphrase, request, connection.profile.journal)
	if err != nil {
		return nil, err
	}
	return &Plan{connection: connection, plan: plan}, nil
}

func (connection *Connection) InspectRecovery(ctx context.Context, passphrase []byte) (syncflow.RecoveryReport, error) {
	return connection.InspectRecoveryWithRemotePassphrase(ctx, passphrase, nil)
}

// InspectRecoveryWithRemotePassphrase 允许用另一台设备设置的新口令核对远端。
func (connection *Connection) InspectRecoveryWithRemotePassphrase(ctx context.Context, local, remote []byte) (syncflow.RecoveryReport, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return syncflow.RecoveryReport{}, err
	}
	defer finish()
	return connection.client.InspectRecovery(operation, local, syncflow.RecoveryRequest{
		Enabled: true, Journal: connection.profile.journal, RemotePassphrase: remote,
	})
}

// DiscardRecovery 按固定目标复查先前核对结果，只放弃未确认的本机候选。
func (connection *Connection) DiscardRecovery(ctx context.Context, local, remote []byte, expected syncflow.RecoveryDiscard) error {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	return connection.client.DiscardRecovery(operation, local, syncflow.RecoveryRequest{
		Enabled: true, Journal: connection.profile.journal, RemotePassphrase: remote,
	}, expected)
}

// ConfirmRecovery 按固定目标重读远端，只为已核对的原始候选补记回执。
func (connection *Connection) ConfirmRecovery(ctx context.Context, passphrase []byte, revision string) (string, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return "", err
	}
	defer finish()
	return connection.client.ConfirmRecovery(operation, passphrase, syncflow.RecoveryRequest{
		Enabled: true, Journal: connection.profile.journal,
	}, revision)
}

// CompleteApplied 不代替偏好/插件应用；只在宿主确认全部本地提交后调用。
func (connection *Connection) CompleteApplied(
	ctx context.Context,
	passphrase []byte,
	revision string,
	checkpoint []byte,
) (syncflow.AppliedState, error) {
	operation, finish, err := connection.begin(ctx)
	if err != nil {
		return syncflow.AppliedState{}, err
	}
	defer finish()
	return connection.client.CompleteApplied(operation, passphrase, syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: connection.profile.journal, ExpectedRevision: revision, Checkpoint: checkpoint,
	})
}

func (connection *Connection) begin(ctx context.Context) (context.Context, func(), error) {
	if connection == nil || connection.client == nil {
		return nil, nil, ErrClosed
	}
	return connection.profile.beginSync(ctx)
}

func (profile *Profile) beginSync(ctx context.Context) (context.Context, func(), error) {
	operation, finish, err := profile.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	if profile.home != "" {
		enabled, err := profile.readEnabled(operation)
		if err != nil || !enabled {
			finish()
			if err != nil {
				return nil, nil, err
			}
			return nil, nil, syncflow.ErrDisabled
		}
	}
	return operation, finish, nil
}

// Plan 保留创建连接的目标和生命周期；关闭 profile 后不能继续上传旧计划。
type Plan struct {
	connection *Connection
	plan       *syncflow.Plan
}

func (plan *Plan) Preview() (syncflow.Preview, error) {
	if plan == nil {
		return syncflow.Preview{}, syncflow.ErrConsumed
	}
	return plan.plan.Preview()
}

// Resolve 返回用户决议后的候选快照，不提交远端，也不消费计划。
func (plan *Plan) Resolve(choices map[syncmerge.ConflictKey]syncmerge.ResolutionChoice) (syncmerge.Snapshot, error) {
	if plan == nil || plan.plan == nil {
		return nil, syncflow.ErrConsumed
	}
	return plan.plan.Resolve(choices)
}

func (plan *Plan) Commit(
	ctx context.Context,
	passphrase []byte,
	choices map[syncmerge.ConflictKey]syncmerge.ResolutionChoice,
) (syncflow.CommitResult, error) {
	if plan == nil || plan.plan == nil {
		return syncflow.CommitResult{}, syncflow.ErrConsumed
	}
	operation, finish, err := plan.connection.begin(ctx)
	if err != nil {
		return syncflow.CommitResult{}, err
	}
	defer finish()
	return plan.plan.Commit(operation, passphrase, choices)
}

func (plan *Plan) Discard() error {
	if plan == nil {
		return nil
	}
	return plan.plan.Discard()
}
