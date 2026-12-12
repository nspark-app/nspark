package install

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"math"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

// journalFormatVersion 是事务日志的当前格式版本。
const journalFormatVersion uint32 = 1

// maxStagingLogicalLength 是逻辑暂存路径的保守长度上限。
const maxStagingLogicalLength = 256

// transactionJournal 是本轮不可变事务记录。
//
// 它包含目标 Record、前一个 transaction ID 和安装根内的逻辑暂存路径。
// current.json 是提交点的权威事实；日志只在完整验证后指导本事务清理。
type transactionJournal struct {
	FormatVersion         uint32
	TransactionID         string
	PreviousTransactionID string
	PreviousRecord        *catalog.Record
	Staging               string
	Record                catalog.Record
	DataMigration         *dataMigrationJournal
}

// dataMigrationJournal 记录代码提交与数据代次之间的恢复绑定。
//
// 目录字段来自 pluginstorage.PrepareMigration；From/To 版本来自事务两侧的
// manifest。恢复只根据 current 的完整记录选择 rollback 或 complete，不把
// 目录重命名描述成跨文件系统和数据存储的崩溃原子事务。
type dataMigrationJournal struct {
	PluginID           string `json:"pluginId"`
	FromSchemaVersion  uint32 `json:"fromSchemaVersion"`
	ToSchemaVersion    uint32 `json:"toSchemaVersion"`
	TemporaryDirectory string `json:"temporaryDirectory"`
	BackupDirectory    string `json:"backupDirectory"`
	HasSource          bool   `json:"hasSource"`
}

// journalWire 是日志 JSON 的结构化解码目标；记录保留原始字节以复用
// catalog.Parse。
type journalWire struct {
	FormatVersion         uint32                `json:"formatVersion"`
	TransactionID         string                `json:"transactionId"`
	PreviousTransactionID string                `json:"previousTransactionId"`
	PreviousRecord        *jsontext.Value       `json:"previousRecord,omitempty"`
	Staging               string                `json:"staging"`
	Record                jsontext.Value        `json:"record"`
	DataMigration         *dataMigrationJournal `json:"dataMigration,omitempty"`
}

// resolveJournalSchema 只构建并解析一次事务日志 schema。
var resolveJournalSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return buildJournalSchema().Resolve(nil)
})

// buildJournalSchema 构造事务日志的 JSON Schema。
//
// schema 负责对象形状、必需字段、字段类型、事务 ID 形态和路径长度；记录
// 语义、路径身份与范围校验仍由 parseJournal 和 catalog.Parse 完成。
func buildJournalSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"formatVersion":         journalUint32Schema(0),
			"transactionId":         journalTransactionIDSchema(),
			"previousTransactionId": journalPreviousTransactionIDSchema(),
			// 更新事务必须同时保存完整的旧 Record；首次安装省略该字段。
			"previousRecord": {Type: "object"},
			"staging":        journalBoundedString(1, maxStagingLogicalLength),
			// 记录结构由 catalog.Parse 负责；这里只要求它是对象。
			"record":        {Type: "object"},
			"dataMigration": dataMigrationJournalSchema(),
		},
		Required: []string{
			"formatVersion",
			"transactionId",
			"previousTransactionId",
			"staging",
			"record",
		},
		AdditionalProperties: journalFalseSchema(),
	}
}

// dataMigrationJournalSchema 描述迁移日志的固定形状；目录安全性由
// pluginstorage.RecoverMigration 再次按固定数据根校验。
func dataMigrationJournalSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"pluginId":           journalBoundedString(3, 128),
			"fromSchemaVersion":  journalUint32Schema(0),
			"toSchemaVersion":    journalUint32Schema(0),
			"temporaryDirectory": journalBoundedString(1, 128),
			"backupDirectory":    journalBoundedString(1, 128),
			"hasSource":          {Type: "boolean"},
		},
		Required: []string{
			"pluginId",
			"fromSchemaVersion",
			"toSchemaVersion",
			"temporaryDirectory",
			"backupDirectory",
			"hasSource",
		},
		AdditionalProperties: journalFalseSchema(),
	}
}

// journalTransactionIDSchema 声明 26 位大写 Base32 事务 ID。
func journalTransactionIDSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(transactionIDLength),
		MaxLength: jsonschema.Ptr(transactionIDLength),
		Pattern:   `^[A-Z2-7]{26}$`,
	}
}

// journalPreviousTransactionIDSchema 允许空值或一个合法事务 ID。
func journalPreviousTransactionIDSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(0),
		MaxLength: jsonschema.Ptr(transactionIDLength),
		Pattern:   `^([A-Z2-7]{26})?$`,
	}
}

// journalBoundedString 返回限制字符数的字符串 schema。
func journalBoundedString(minLength, maxLength int) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:      "string",
		MinLength: jsonschema.Ptr(minLength),
		MaxLength: jsonschema.Ptr(maxLength),
	}
}

// journalUint32Schema 返回限定在 uint32 范围且不小于 minValue 的整数 schema。
func journalUint32Schema(minValue uint32) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:    "integer",
		Minimum: jsonschema.Ptr(float64(minValue)),
		Maximum: jsonschema.Ptr(float64(math.MaxUint32)),
	}
}

// journalFalseSchema 返回拒绝任意值的 schema，用于禁止额外字段。
func journalFalseSchema() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}

// encodeJournal 校验并编码一条事务日志。
func encodeJournal(journal transactionJournal) ([]byte, error) {
	if journal.FormatVersion != journalFormatVersion {
		return nil, fmt.Errorf("%w: unsupported format version %d", ErrInvalidJournal, journal.FormatVersion)
	}
	if !isTransactionID(journal.TransactionID) {
		return nil, fmt.Errorf("%w: transaction id %q", ErrInvalidJournal, journal.TransactionID)
	}
	if journal.PreviousTransactionID != "" {
		if !isTransactionID(journal.PreviousTransactionID) || journal.PreviousTransactionID == journal.TransactionID {
			return nil, fmt.Errorf("%w: previous transaction id %q", ErrInvalidJournal, journal.PreviousTransactionID)
		}
		if journal.PreviousRecord == nil {
			return nil, fmt.Errorf("%w: previous record is required", ErrInvalidJournal)
		}
	} else if journal.PreviousRecord != nil {
		return nil, fmt.Errorf("%w: previous record without previous transaction", ErrInvalidJournal)
	}
	if err := validateStagingLogical(journal.Staging); err != nil {
		return nil, err
	}
	if journal.Record.TransactionID != journal.TransactionID {
		return nil, fmt.Errorf("%w: record transaction id %q does not match %q",
			ErrInvalidJournal, journal.Record.TransactionID, journal.TransactionID)
	}
	if err := validateDataMigrationJournal(journal); err != nil {
		return nil, err
	}

	recordData, err := catalog.Encode(journal.Record)
	if err != nil {
		return nil, fmt.Errorf("%w: record: %w", ErrInvalidJournal, err)
	}
	var previousRecordData *jsontext.Value
	if journal.PreviousRecord != nil {
		if journal.PreviousRecord.Manifest.ID != journal.Record.Manifest.ID ||
			journal.PreviousRecord.TransactionID != journal.PreviousTransactionID {
			return nil, fmt.Errorf("%w: previous record identity does not match previous transaction",
				ErrInvalidJournal)
		}
		encodedPrevious, err := catalog.Encode(*journal.PreviousRecord)
		if err != nil {
			return nil, fmt.Errorf("%w: previous record: %w", ErrInvalidJournal, err)
		}
		previous := jsontext.Value(encodedPrevious)
		previousRecordData = &previous
	}

	data, err := json.Marshal(journalWire{
		FormatVersion:         journal.FormatVersion,
		TransactionID:         journal.TransactionID,
		PreviousTransactionID: journal.PreviousTransactionID,
		PreviousRecord:        previousRecordData,
		Staging:               journal.Staging,
		Record:                recordData,
		DataMigration:         journal.DataMigration,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: encode: %w", ErrInvalidJournal, err)
	}

	return data, nil
}

// parseJournal 严格解析并验证一条事务日志。
//
// expectedID 与 expectedTx 来自日志在磁盘上的位置；两者都必须在解析后与
// 记录身份、目标目录和暂存路径一致，避免任意保存路径被当作清理指令。
func parseJournal(data []byte, expectedID, expectedTx string) (transactionJournal, error) {
	if err := validateSingleSegment(expectedID); err != nil {
		return transactionJournal{}, err
	}
	if !isTransactionID(expectedTx) {
		return transactionJournal{}, fmt.Errorf("%w: transaction id %q", ErrInvalidJournal, expectedTx)
	}

	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return transactionJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}

	schema, err := resolveJournalSchema()
	if err != nil {
		return transactionJournal{}, fmt.Errorf("install: internal journal schema error: %w", err)
	}
	if err := schema.Validate(raw); err != nil {
		return transactionJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}

	var wire journalWire
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return transactionJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}
	if wire.FormatVersion != journalFormatVersion {
		return transactionJournal{}, fmt.Errorf("%w: unsupported format version %d", ErrInvalidJournal, wire.FormatVersion)
	}
	if wire.TransactionID != expectedTx {
		return transactionJournal{}, fmt.Errorf("%w: transaction id %q does not match file name %q",
			ErrInvalidJournal, wire.TransactionID, expectedTx)
	}
	if wire.PreviousTransactionID != "" {
		if !isTransactionID(wire.PreviousTransactionID) || wire.PreviousTransactionID == expectedTx {
			return transactionJournal{}, fmt.Errorf("%w: previous transaction id %q",
				ErrInvalidJournal, wire.PreviousTransactionID)
		}
		if wire.PreviousRecord == nil {
			return transactionJournal{}, fmt.Errorf("%w: previous record is required", ErrInvalidJournal)
		}
	} else if wire.PreviousRecord != nil {
		return transactionJournal{}, fmt.Errorf("%w: previous record without previous transaction", ErrInvalidJournal)
	}
	if err := validateStagingLogical(wire.Staging); err != nil {
		return transactionJournal{}, err
	}

	record, err := catalog.Parse(wire.Record)
	if err != nil {
		return transactionJournal{}, fmt.Errorf("%w: record: %w", ErrInvalidJournal, err)
	}
	if record.TransactionID != expectedTx {
		return transactionJournal{}, fmt.Errorf("%w: record transaction id %q does not match file name %q",
			ErrInvalidJournal, record.TransactionID, expectedTx)
	}
	if record.Manifest.ID != expectedID {
		return transactionJournal{}, fmt.Errorf("%w: record plugin id %q does not match directory %q",
			ErrInvalidJournal, record.Manifest.ID, expectedID)
	}
	expectedDirectory, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, expectedTx)
	if err != nil {
		return transactionJournal{}, fmt.Errorf("%w: record directory: %w", ErrInvalidJournal, err)
	}
	if record.Directory != expectedDirectory {
		return transactionJournal{}, fmt.Errorf("%w: record directory %q, want %q",
			ErrInvalidJournal, record.Directory, expectedDirectory)
	}

	var previousRecord *catalog.Record
	if wire.PreviousRecord != nil {
		parsedPrevious, err := catalog.Parse(*wire.PreviousRecord)
		if err != nil {
			return transactionJournal{}, fmt.Errorf("%w: previous record: %w", ErrInvalidJournal, err)
		}
		if parsedPrevious.Manifest.ID != expectedID || parsedPrevious.TransactionID != wire.PreviousTransactionID {
			return transactionJournal{}, fmt.Errorf("%w: previous record identity does not match previous transaction",
				ErrInvalidJournal)
		}
		previousRecord = &parsedPrevious
	}

	journal := transactionJournal{
		FormatVersion:         wire.FormatVersion,
		TransactionID:         wire.TransactionID,
		PreviousTransactionID: wire.PreviousTransactionID,
		PreviousRecord:        previousRecord,
		Staging:               wire.Staging,
		Record:                record,
		DataMigration:         wire.DataMigration,
	}
	if err := validateDataMigrationJournal(journal); err != nil {
		return transactionJournal{}, err
	}

	return journal, nil
}

// validateDataMigrationJournal 确认迁移日志同时绑定更新两侧的清单版本。
func validateDataMigrationJournal(journal transactionJournal) error {
	if journal.DataMigration == nil {
		return nil
	}
	if journal.PreviousRecord == nil || journal.PreviousTransactionID == "" {
		return fmt.Errorf("%w: data migration requires a previous record", ErrInvalidJournal)
	}
	migration := journal.DataMigration
	if migration.PluginID != journal.Record.Manifest.ID ||
		migration.PluginID != journal.PreviousRecord.Manifest.ID ||
		migration.FromSchemaVersion != journal.PreviousRecord.Manifest.DataSchemaVersion ||
		migration.ToSchemaVersion != journal.Record.Manifest.DataSchemaVersion ||
		migration.FromSchemaVersion >= migration.ToSchemaVersion {
		return fmt.Errorf("%w: data migration schema versions do not match records", ErrInvalidJournal)
	}
	descriptor := pluginstorage.MigrationDescriptor{
		PluginID:           migration.PluginID,
		TemporaryDirectory: migration.TemporaryDirectory,
		BackupDirectory:    migration.BackupDirectory,
		HasSource:          migration.HasSource,
	}
	if err := pluginstorage.ValidateMigrationDescriptor(descriptor); err != nil {
		return fmt.Errorf("%w: data migration descriptor: %w", ErrInvalidJournal, err)
	}

	return nil
}

// transactionIDLength 与 catalog 的事务 ID 长度保持一致。
const transactionIDLength = 26

// isTransactionID 判断值是否为 26 位大写 RFC 4648 Base32 文本。
//
// 这里独立检查是因为日志文件名先于记录解析；记录级仍以 catalog.Parse 为准。
func isTransactionID(value string) bool {
	if len(value) != transactionIDLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}

	return true
}
