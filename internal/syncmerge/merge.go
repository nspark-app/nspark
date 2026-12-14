// Package syncmerge 提供与传输和加密协议无关的配置三方合并。
//
// Snapshot 必须保留删除记录为 Tombstone，避免另一份旧快照把已删除记录复活。
// 本包只比较结构化字段，不读取文件、网络或凭据，也不决定同步 envelope 的格式。
package syncmerge

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"unicode/utf8"
)

var (
	// ErrInvalidSnapshot 表示快照记录、字段或 JSON 值不满足领域合同。
	ErrInvalidSnapshot = errors.New("syncmerge: invalid snapshot")
	// ErrMissingTombstone 表示基线中的记录在一侧直接消失，无法判断这是删除还是不完整快照。
	ErrMissingTombstone = errors.New("syncmerge: record deletion requires tombstone")
	// ErrUnresolvedConflict 表示仍有冲突没有用户决议。
	ErrUnresolvedConflict = errors.New("syncmerge: unresolved conflict")
	// ErrUnknownConflict 表示决议包含本次合并没有产生的冲突键。
	ErrUnknownConflict = errors.New("syncmerge: unknown conflict")
	// ErrInvalidChoice 表示用户选择了未知的决议来源。
	ErrInvalidChoice = errors.New("syncmerge: invalid resolution choice")
)

// Snapshot 是按记录 ID 索引的同步快照。
//
// 记录删除后必须保留同 ID 的 Tombstone；直接从 Snapshot 删除已有记录会使
// 三方合并无法区分“已删除”和“不完整快照”。
type Snapshot map[string]Record

// Record 是一个可按字段合并的配置记录。
//
// Fields 中的值必须是合法 JSON；合并入口会复制并规范化 JSON。Tombstone 记录
// 不应携带字段，字段删除则表现为非 Tombstone 记录中缺少该字段。
type Record struct {
	ID        string
	Fields    map[string]jsontext.Value
	Tombstone bool
}

// ValueState 是冲突 diff 中某一侧的状态。
//
// 记录冲突时 Present/Tombstone 表示记录是否存在及是否为墓碑；字段冲突时
// Present 表示字段是否存在，Value 保存存在时的 JSON 值。
type ValueState struct {
	Present   bool
	Tombstone bool
	Value     jsontext.Value
}

// ConflictKey 唯一标识一条记录级或字段级冲突。
type ConflictKey struct {
	RecordID string
	// Record 为 true 时表示整个记录的删除/修改冲突，Field 为空。
	Record bool
	Field  string
}

// Conflict 保存共同基线、本地和远端的三份状态，供 UI 展示 diff。
type Conflict struct {
	Key    ConflictKey
	Base   ValueState
	Local  ValueState
	Remote ValueState
	// Changes 仅说明记录删除冲突中另一侧的修改，不产生额外决议。
	Changes []FieldChange
}

type FieldChange struct {
	Field  string
	Base   ValueState
	Local  ValueState
	Remote ValueState
}

// Clone 使预览中的 JSON 与计划持有的值互不影响。
func (conflict Conflict) Clone() Conflict {
	conflict.Base.Value = conflict.Base.Value.Clone()
	conflict.Local.Value = conflict.Local.Value.Clone()
	conflict.Remote.Value = conflict.Remote.Value.Clone()
	conflict.Changes = slices.Clone(conflict.Changes)
	for index := range conflict.Changes {
		change := &conflict.Changes[index]
		change.Base.Value = change.Base.Value.Clone()
		change.Local.Value = change.Local.Value.Clone()
		change.Remote.Value = change.Remote.Value.Clone()
	}
	return conflict
}

// ResolutionChoice 表示用户要保留哪一侧的冲突值。
type ResolutionChoice uint8

const (
	// ChoiceBase 保留共同基线值，适用于用户明确放弃两侧修改的场景。
	ChoiceBase ResolutionChoice = iota + 1
	// ChoiceLocal 保留本地值。
	ChoiceLocal
	// ChoiceRemote 保留远端值。
	ChoiceRemote
)

// MergeResult 是三方合并结果。
//
// AutoMerged 会包含无冲突字段，并在冲突字段处保留基线值作为 diff 预览占位；
// Conflicts 非空时不能直接提交 AutoMerged，必须调用 Resolve 生成完整快照。
type MergeResult struct {
	AutoMerged Snapshot
	Conflicts  []Conflict

	base       Snapshot
	local      Snapshot
	remote     Snapshot
	autoMerged Snapshot
	conflicts  []ConflictKey
}

// Merge 比较共同基线、本地快照和远端快照，返回自动合并结果及待用户处理的冲突。
//
// 单边修改自动合并；同一字段的不同修改、删除与修改冲突，以及记录级删除与
// 修改冲突都不会默认选择任一侧。三份输入不会被修改。
func Merge(base, local, remote Snapshot) (MergeResult, error) {
	base, err := prepareSnapshot(base)
	if err != nil {
		return MergeResult{}, fmt.Errorf("%w: base: %v", ErrInvalidSnapshot, err)
	}
	local, err = prepareSnapshot(local)
	if err != nil {
		return MergeResult{}, fmt.Errorf("%w: local: %v", ErrInvalidSnapshot, err)
	}
	remote, err = prepareSnapshot(remote)
	if err != nil {
		return MergeResult{}, fmt.Errorf("%w: remote: %v", ErrInvalidSnapshot, err)
	}

	result := MergeResult{
		AutoMerged: Snapshot{},
		base:       base,
		local:      local,
		remote:     remote,
	}
	for _, id := range sortedRecordIDs(base, local, remote) {
		merged, conflicts, err := mergeRecord(id, base, local, remote)
		if err != nil {
			return MergeResult{}, err
		}
		if merged != nil {
			result.AutoMerged[id] = merged.Clone()
		}
		result.Conflicts = append(result.Conflicts, conflicts...)
	}
	result.autoMerged = result.AutoMerged.Clone()
	for _, conflict := range result.Conflicts {
		result.conflicts = append(result.conflicts, conflict.Key)
	}

	return result, nil
}

// Resolve 应用每条冲突的用户选择，生成可作为新基线候选的完整快照。
// 选择表必须覆盖全部冲突且不能包含未知键；没有冲突时可传 nil。
func (result MergeResult) Resolve(choices map[ConflictKey]ResolutionChoice) (Snapshot, error) {
	conflicts := make(map[ConflictKey]struct{}, len(result.conflicts))
	for _, key := range result.conflicts {
		conflicts[key] = struct{}{}
	}
	for key := range choices {
		if _, ok := conflicts[key]; !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownConflict, key.RecordID)
		}
	}
	for _, key := range result.conflicts {
		if _, ok := choices[key]; !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnresolvedConflict, key.RecordID)
		}
	}

	resolved := result.autoMerged.Clone()
	for _, key := range result.conflicts {
		choice := choices[key]
		if choice != ChoiceBase && choice != ChoiceLocal && choice != ChoiceRemote {
			return nil, fmt.Errorf("%w: %d", ErrInvalidChoice, choice)
		}
		if key.Record {
			applyRecordChoice(resolved, key.RecordID, choice, result)
			continue
		}
		applyFieldChoice(resolved, key, choice, result)
	}
	if err := Validate(resolved); err != nil {
		return nil, fmt.Errorf("%w: resolved: %v", ErrInvalidSnapshot, err)
	}

	return resolved, nil
}

// Validate 检查快照的结构和所有字段 JSON，不改变输入。
func Validate(snapshot Snapshot) error {
	_, err := prepareSnapshot(snapshot)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSnapshot, err)
	}
	return nil
}

// Clone 返回不共享记录、字段和 JSON 字节的快照副本。
func (snapshot Snapshot) Clone() Snapshot {
	cloned := make(Snapshot, len(snapshot))
	for id, record := range snapshot {
		cloned[id] = record.Clone()
	}
	return cloned
}

// Clone 返回不共享字段和 JSON 字节的记录副本。
func (record Record) Clone() Record {
	cloned := Record{ID: record.ID, Tombstone: record.Tombstone}
	if record.Fields == nil {
		return cloned
	}
	cloned.Fields = make(map[string]jsontext.Value, len(record.Fields))
	for name, value := range record.Fields {
		cloned.Fields[name] = value.Clone()
	}
	return cloned
}

func prepareSnapshot(snapshot Snapshot) (Snapshot, error) {
	prepared := make(Snapshot, len(snapshot))
	for id, record := range snapshot {
		if err := validateRecordKey(id, record); err != nil {
			return nil, err
		}
		preparedRecord := Record{ID: id, Tombstone: record.Tombstone}
		if record.Tombstone {
			if len(record.Fields) != 0 {
				return nil, fmt.Errorf("record %q tombstone contains fields", id)
			}
			prepared[id] = preparedRecord
			continue
		}
		preparedRecord.Fields = make(map[string]jsontext.Value, len(record.Fields))
		for name, value := range record.Fields {
			if !utf8.ValidString(name) {
				return nil, fmt.Errorf("record %q has invalid field name", id)
			}
			canonical := value.Clone()
			if len(canonical) == 0 {
				return nil, fmt.Errorf("record %q field %q is empty", id, name)
			}
			if err := canonical.Canonicalize(); err != nil {
				return nil, fmt.Errorf("record %q field %q is invalid JSON", id, name)
			}
			preparedRecord.Fields[name] = canonical
		}
		prepared[id] = preparedRecord
	}

	return prepared, nil
}

func validateRecordKey(id string, record Record) error {
	if id == "" || record.ID != id || !utf8.ValidString(id) || bytes.IndexByte([]byte(id), 0) >= 0 {
		return fmt.Errorf("record ID %q is not valid", id)
	}
	return nil
}

func mergeRecord(id string, base, local, remote Snapshot) (*Record, []Conflict, error) {
	baseRecord, baseOK := base[id]
	localRecord, localOK := local[id]
	remoteRecord, remoteOK := remote[id]

	if baseOK && (!localOK || !remoteOK) {
		return nil, nil, fmt.Errorf("%w: record %q", ErrMissingTombstone, id)
	}
	if !baseOK {
		if !localOK {
			if !remoteOK {
				return nil, nil, nil
			}
			copy := remoteRecord.Clone()
			return &copy, nil, nil
		}
		if !remoteOK {
			copy := localRecord.Clone()
			return &copy, nil, nil
		}
	}

	if recordsEqual(localRecord, remoteRecord) {
		copy := localRecord.Clone()
		return &copy, nil, nil
	}
	if baseOK && recordsEqual(localRecord, baseRecord) {
		copy := remoteRecord.Clone()
		return &copy, nil, nil
	}
	if baseOK && recordsEqual(remoteRecord, baseRecord) {
		copy := localRecord.Clone()
		return &copy, nil, nil
	}

	if localRecord.Tombstone || remoteRecord.Tombstone {
		return baseRecordForPreview(baseOK, baseRecord), []Conflict{recordConflict(id, baseOK, baseRecord, localRecord, remoteRecord)}, nil
	}

	merged, conflicts := mergeFields(id, baseRecord, baseOK, localRecord, remoteRecord)
	return &merged, conflicts, nil
}

func sortedFields(base, local, remote Record) []string {
	fieldNames := make(map[string]struct{}, len(base.Fields)+len(local.Fields)+len(remote.Fields))
	for name := range base.Fields {
		fieldNames[name] = struct{}{}
	}
	for name := range local.Fields {
		fieldNames[name] = struct{}{}
	}
	for name := range remote.Fields {
		fieldNames[name] = struct{}{}
	}
	return slices.Sorted(maps.Keys(fieldNames))
}

func mergeFields(id string, base Record, baseOK bool, local, remote Record) (Record, []Conflict) {
	merged := Record{ID: id, Fields: map[string]jsontext.Value{}}
	conflicts := make([]Conflict, 0)
	for _, name := range sortedFields(base, local, remote) {
		baseState := fieldState(base, baseOK, name)
		localState := fieldState(local, true, name)
		remoteState := fieldState(remote, true, name)
		chosen, conflict := chooseField(baseState, localState, remoteState)
		if conflict {
			conflicts = append(conflicts, Conflict{
				Key:    ConflictKey{RecordID: id, Field: name},
				Base:   baseState,
				Local:  localState,
				Remote: remoteState,
			})
			chosen = baseState
		}
		if chosen.Present {
			merged.Fields[name] = chosen.Value.Clone()
		}
	}

	return merged, conflicts
}

func chooseField(base, local, remote ValueState) (ValueState, bool) {
	if statesEqual(local, remote) {
		return local, false
	}
	if statesEqual(local, base) {
		return remote, false
	}
	if statesEqual(remote, base) {
		return local, false
	}
	return ValueState{}, true
}

func fieldState(record Record, present bool, name string) ValueState {
	if !present || record.Tombstone {
		return ValueState{}
	}
	value, ok := record.Fields[name]
	if !ok {
		return ValueState{}
	}
	return ValueState{Present: true, Value: value.Clone()}
}

func recordState(present bool, record Record) ValueState {
	if !present {
		return ValueState{}
	}
	return ValueState{Present: true, Tombstone: record.Tombstone}
}

func recordConflict(id string, baseOK bool, base, local, remote Record) Conflict {
	conflict := Conflict{
		Key:    ConflictKey{RecordID: id, Record: true},
		Base:   recordState(baseOK, base),
		Local:  recordState(true, local),
		Remote: recordState(true, remote),
	}
	for _, name := range sortedFields(base, local, remote) {
		change := FieldChange{
			Field: name, Base: fieldState(base, baseOK, name),
			Local: fieldState(local, true, name), Remote: fieldState(remote, true, name),
		}
		modified := change.Local
		if local.Tombstone {
			modified = change.Remote
		}
		if !statesEqual(change.Base, modified) {
			conflict.Changes = append(conflict.Changes, change)
		}
	}
	return conflict
}

func baseRecordForPreview(baseOK bool, record Record) *Record {
	if !baseOK {
		return nil
	}
	base := record.Clone()
	return &base
}

func recordsEqual(left, right Record) bool {
	if left.ID != right.ID || left.Tombstone != right.Tombstone || len(left.Fields) != len(right.Fields) {
		return false
	}
	for name, value := range left.Fields {
		if other, ok := right.Fields[name]; !ok || !bytes.Equal(value, other) {
			return false
		}
	}
	return true
}

func statesEqual(left, right ValueState) bool {
	return left.Present == right.Present && left.Tombstone == right.Tombstone && bytes.Equal(left.Value, right.Value)
}

func applyRecordChoice(resolved Snapshot, id string, choice ResolutionChoice, result MergeResult) {
	source := result.base
	switch choice {
	case ChoiceLocal:
		source = result.local
	case ChoiceRemote:
		source = result.remote
	}
	record, ok := source[id]
	if !ok {
		delete(resolved, id)
		return
	}
	resolved[id] = record.Clone()
}

func applyFieldChoice(resolved Snapshot, key ConflictKey, choice ResolutionChoice, result MergeResult) {
	source := result.base
	switch choice {
	case ChoiceLocal:
		source = result.local
	case ChoiceRemote:
		source = result.remote
	}
	record, ok := resolved[key.RecordID]
	if !ok || record.Tombstone {
		return
	}
	selected, selectedOK := source[key.RecordID]
	if !selectedOK || selected.Tombstone {
		delete(record.Fields, key.Field)
		resolved[key.RecordID] = record
		return
	}
	value, valueOK := selected.Fields[key.Field]
	if valueOK {
		record.Fields[key.Field] = value.Clone()
	} else {
		delete(record.Fields, key.Field)
	}
	resolved[key.RecordID] = record
}

func sortedRecordIDs(snapshots ...Snapshot) []string {
	ids := make(map[string]struct{})
	for _, snapshot := range snapshots {
		for id := range snapshot {
			ids[id] = struct{}{}
		}
	}
	result := make([]string, 0, len(ids))
	for id := range ids {
		result = append(result, id)
	}
	sort.Strings(result)
	return result
}
