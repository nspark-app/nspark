package manifest

import "errors"

var (
	// ErrMigrationRequired 表示数据 schema 发生升级但候选清单没有迁移入口。
	ErrMigrationRequired = errors.New("plugin manifest: data migration entry is required")
	// ErrMigrationDowngrade 表示候选代码声明的数据 schema 低于当前版本。
	ErrMigrationDowngrade = errors.New("plugin manifest: data schema downgrade is unsupported")
)

// MigrationPlan 描述一次已通过清单校验的数据 schema 变更。
//
// FromVersion 为当前已安装代码的数据版本，ToVersion 与 Entry 来自候选清单。
// Required 为 false 时表示版本没有变化，安装提交可以直接复用现有数据。
type MigrationPlan struct {
	FromVersion uint32
	ToVersion   uint32
	Entry       string
	Required    bool
}

// PlanMigration 根据当前与候选清单生成迁移计划。
//
// 版本只能向前升级；升级必须显式提供已经过 Parse 校验的迁移入口。初次安装
// 没有当前清单时由安装事务自行处理，不使用本函数推断数据来源。
func PlanMigration(current, candidate Manifest) (MigrationPlan, error) {
	plan := MigrationPlan{
		FromVersion: current.DataSchemaVersion,
		ToVersion:   candidate.DataSchemaVersion,
		Entry:       candidate.DataMigrationEntry,
	}
	if candidate.DataSchemaVersion == current.DataSchemaVersion {
		return plan, nil
	}
	if candidate.DataSchemaVersion < current.DataSchemaVersion {
		return MigrationPlan{}, ErrMigrationDowngrade
	}
	if candidate.DataMigrationEntry == "" {
		return MigrationPlan{}, ErrMigrationRequired
	}

	plan.Required = true

	return plan, nil
}
