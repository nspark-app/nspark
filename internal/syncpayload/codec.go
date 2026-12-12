// Package syncpayload 将同步领域快照编解码为有界、严格校验的明文载荷。
//
// 构造时必须提供本地领域 schema；远端不能指定或扩展可同步的数据范围。
// 本包不加密、不读写设置或文件，输出只能交给认证加密层后再上传。
package syncpayload

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math/big"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/syncmerge"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

const (
	Format        = "nspark.sync.payload"
	MaxBytes      = syncproto.MaxPlaintextBytes
	MaxRecords    = 2048
	MaxFields     = 128
	MaxNameBytes  = 256
	MaxFieldBytes = 64 << 10
)

var (
	ErrInvalidSchema  = errors.New("syncpayload: invalid local schema")
	ErrInvalidPayload = errors.New("syncpayload: invalid payload")
)

// Codec 固定本地理解的载荷版本和领域白名单，可被并发只读使用。
type Codec struct {
	version uint32
	schema  *jsonschema.Resolved
	domain  *jsonschema.Resolved
}

type document struct {
	Format  string                `json:"format"`
	Version uint32                `json:"version"`
	Records map[string]wireRecord `json:"records"`
}

type wireRecord struct {
	Tombstone bool                      `json:"tombstone"`
	Fields    map[string]jsontext.Value `json:"fields"`
}

// New 将通用结构约束与 recordsSchema 取交集；后者校验整个 records 对象，
// 必须由宿主定义记录及字段白名单。schema 被复制，外部引用不加载。
func New(version uint32, recordsSchema *jsonschema.Schema) (*Codec, error) {
	if version == 0 || recordsSchema == nil {
		return nil, ErrInvalidSchema
	}
	encoded, err := json.Marshal(recordsSchema)
	if err != nil {
		return nil, ErrInvalidSchema
	}
	var numericCheck any
	if err := json.Unmarshal(encoded, &numericCheck, json.WithUnmarshalers(exactNumbers)); err != nil {
		return nil, ErrInvalidSchema
	}
	var localSchema jsonschema.Schema
	if err := json.Unmarshal(encoded, &localSchema); err != nil {
		return nil, ErrInvalidSchema
	}
	domain, err := localSchema.Resolve(nil)
	if err != nil {
		return nil, ErrInvalidSchema
	}
	schema, err := payloadSchema(version).Resolve(nil)
	if err != nil {
		return nil, ErrInvalidSchema
	}
	return &Codec{version: version, schema: schema, domain: domain}, nil
}

// Version 只来自本地构造参数，用于选择同步加密层接受的载荷版本。
func (codec *Codec) Version() uint32 {
	if codec == nil {
		return 0
	}
	return codec.version
}

// Encode 校验快照及领域白名单，生成确定性的 JSON；不修改或接管输入。
func (codec *Codec) Encode(snapshot syncmerge.Snapshot) ([]byte, error) {
	if codec == nil || codec.schema == nil || codec.domain == nil {
		return nil, ErrInvalidSchema
	}
	if err := checkSize(snapshot); err != nil {
		return nil, err
	}
	if err := syncmerge.Validate(snapshot); err != nil {
		return nil, ErrInvalidPayload
	}
	records := make(map[string]wireRecord, len(snapshot))
	for id, record := range snapshot {
		records[id] = wireRecord{Tombstone: record.Tombstone, Fields: record.Fields}
	}
	data, err := json.Marshal(document{Format: Format, Version: codec.version, Records: records}, json.Deterministic(true))
	if err != nil {
		return nil, ErrInvalidPayload
	}
	if err := codec.validateJSON(data); err != nil {
		clear(data)
		return nil, err
	}
	return data, nil
}

// Decode 拒绝未知成员、重复键、类型错误、越界及领域不支持的记录或字段。
// 失败不交付半份快照；成功返回的数据不与输入字节共享底层存储。
func (codec *Codec) Decode(data []byte) (syncmerge.Snapshot, error) {
	if codec == nil || codec.schema == nil || codec.domain == nil {
		return nil, ErrInvalidSchema
	}
	if err := codec.validateJSON(data); err != nil {
		return nil, err
	}
	var payload document
	if err := json.Unmarshal(data, &payload, json.RejectUnknownMembers(true)); err != nil {
		return nil, ErrInvalidPayload
	}
	snapshot := make(syncmerge.Snapshot, len(payload.Records))
	for id, record := range payload.Records {
		snapshot[id] = syncmerge.Record{ID: id, Tombstone: record.Tombstone, Fields: record.Fields}
	}
	if err := checkSize(snapshot); err != nil {
		return nil, err
	}
	if err := syncmerge.Validate(snapshot); err != nil {
		return nil, ErrInvalidPayload
	}
	return snapshot, nil
}

func (codec *Codec) validateJSON(data []byte) error {
	if len(data) == 0 || len(data) > MaxBytes {
		return ErrInvalidPayload
	}
	var raw any
	if err := json.Unmarshal(data, &raw, json.WithUnmarshalers(exactNumbers)); err != nil {
		return ErrInvalidPayload
	}
	if err := codec.schema.Validate(raw); err != nil {
		return ErrInvalidPayload
	}
	if err := codec.domain.Validate(raw.(map[string]any)["records"]); err != nil {
		return ErrInvalidPayload
	}
	return nil
}

// 当前校验库的 JSON 类型判断使用 float64；拒绝不能按最短十进制往返的数值，
// 不允许舍入后通过 integer、const 或 enum 校验却交付另一份原始数值。
// 高精度值应由领域 schema 使用字符串表达。数值长度及指数上限限制有理数比较成本。
var exactNumbers = json.UnmarshalFromFunc(func(decoder *jsontext.Decoder, value *any) error {
	if decoder.PeekKind() != '0' {
		return errors.ErrUnsupported
	}
	token, err := decoder.ReadToken()
	if err != nil {
		return ErrInvalidPayload
	}
	raw := token.String()
	if len(raw) > 128 {
		return ErrInvalidPayload
	}
	if exponentIndex := strings.IndexAny(raw, "eE"); exponentIndex >= 0 {
		exponent, err := strconv.ParseInt(raw[exponentIndex+1:], 10, 16)
		if err != nil || exponent < -400 || exponent > 400 {
			return ErrInvalidPayload
		}
	}
	number, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return ErrInvalidPayload
	}
	original, originalOK := new(big.Rat).SetString(raw)
	roundTrip, roundTripOK := new(big.Rat).SetString(strconv.FormatFloat(number, 'g', -1, 64))
	if !originalOK || !roundTripOK || original.Cmp(roundTrip) != 0 {
		return ErrInvalidPayload
	}
	*value = number
	return nil
})

// checkSize 在复制和规范化 JSON 前设资源上限；结构及业务字段交给 schema 校验。
func checkSize(snapshot syncmerge.Snapshot) error {
	if len(snapshot) > MaxRecords {
		return ErrInvalidPayload
	}
	total := 0
	for id, record := range snapshot {
		if len(id) > MaxNameBytes || len(record.Fields) > MaxFields {
			return ErrInvalidPayload
		}
		total += len(id)
		for name, value := range record.Fields {
			if len(name) > MaxNameBytes || len(value) > MaxFieldBytes {
				return ErrInvalidPayload
			}
			total += len(name) + len(value)
			if total > MaxBytes {
				return ErrInvalidPayload
			}
		}
	}
	return nil
}
