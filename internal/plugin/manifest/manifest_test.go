package manifest

import (
	"encoding/json/v2"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
)

const fullManifestJSON = `{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": "dev.example.timestamp-tools",
  "name": "时间戳工具",
  "version": "1.0.0",
  "entry": "bundle.js",
  "description": "在时间戳与带时区日期之间转换",
  "category": "开发工具",
  "icon": "assets/icon.png",
  "keywords": ["timestamp", "unix", "时间戳", "日期"],
  "hostApiVersion": 1,
  "runtime": {"nsgo": "0.5.0"},
  "capabilities": ["clipboard.read", "clipboard.write"]
}`

const minimalManifestJSON = `{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": "dev.example.minimal",
  "name": "Minimal",
  "version": "0.1.0",
  "entry": "bundle.js",
  "hostApiVersion": 1,
  "runtime": {"nsgo": "0.5.0"}
}`

// parseValid 解析必须成功的清单，失败时终止测试。
func parseValid(t *testing.T, data string) Manifest {
	t.Helper()

	m, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}

	return m
}

// parseManifest 将清单结构体编码为 JSON 后交给 Parse，便于覆盖语义错误。
func parseManifest(t *testing.T, m Manifest) error {
	t.Helper()

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("json.Marshal() error = %v", err)
	}
	_, err = Parse(data)

	return err
}

func TestParseValid(t *testing.T) {
	t.Parallel()

	t.Run("full manifest without signature", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, fullManifestJSON)
		if m.Format != Format || m.FormatVersion != FormatVersion || m.Target != Target {
			t.Fatalf("unexpected format fields: %+v", m)
		}
		if m.ID != "dev.example.timestamp-tools" || m.Name != "时间戳工具" || m.Version != "1.0.0" {
			t.Fatalf("unexpected identity fields: %+v", m)
		}
		if m.Entry != "bundle.js" || m.Icon != "assets/icon.png" {
			t.Fatalf("unexpected paths: %+v", m)
		}
		if m.Category != "开发工具" {
			t.Fatalf("Category = %q, want 开发工具", m.Category)
		}
		if len(m.Keywords) != 4 || len(m.Capabilities) != 2 {
			t.Fatalf("unexpected collections: %+v", m)
		}
		if m.HostAPIVersion != 1 || m.Runtime.NSGo != "0.5.0" {
			t.Fatalf("unexpected compatibility fields: %+v", m)
		}
	})

	t.Run("minimal manifest omits optional fields", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		if m.Description != "" || m.Category != "" || m.Icon != "" || m.Keywords != nil || m.Capabilities != nil {
			t.Fatalf("optional fields should be empty: %+v", m)
		}
	})

	t.Run("explicit empty arrays match omitted fields", func(t *testing.T) {
		t.Parallel()

		// 安装记录以 omitempty 落盘；显式空数组必须与省略字段解析一致，
		// 否则重开安装根会把合法版本误判为清单篡改。
		omitted := parseValid(t, minimalManifestJSON)
		explicit := parseValid(t, strings.Replace(minimalManifestJSON,
			`"version": "0.1.0",`,
			`"version": "0.1.0",
  "keywords": [],
  "capabilities": [],`, 1))
		if explicit.Keywords != nil || explicit.Capabilities != nil {
			t.Fatalf("explicit empty arrays should be nil: %+v", explicit)
		}
		if !reflect.DeepEqual(omitted, explicit) {
			t.Fatalf("explicit empty arrays differ from omitted fields: %+v vs %+v", explicit, omitted)
		}
	})

	t.Run("explicit empty entry collections match omitted fields", func(t *testing.T) {
		t.Parallel()

		entry := `"entries": [{"code":"archive","title":"压缩文件","type":"files"}]`
		omitted := parseValid(t, strings.Replace(minimalManifestJSON,
			`"version": "0.1.0",`, `"version": "0.1.0",`+entry+`,`, 1))
		explicit := parseValid(t, strings.Replace(minimalManifestJSON,
			`"version": "0.1.0",`,
			`"version": "0.1.0", "entries": [{"code":"archive","title":"压缩文件","type":"files","keywords":[],"params":{},"extensions":[]}],`, 1))
		if !reflect.DeepEqual(omitted, explicit) {
			t.Fatalf("explicit empty entry collections differ from omitted fields: %+v vs %+v", explicit, omitted)
		}
		entryValue := explicit.Entries[0]
		if entryValue.Keywords != nil || entryValue.Params != nil || entryValue.Extensions != nil {
			t.Fatalf("explicit empty entry collections should be nil: %+v", entryValue)
		}
	})

	t.Run("underscore is not precluded in id", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.ID = "dev.example.my_plugin"
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})

	t.Run("prerelease and build metadata", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.Version = "1.0.0-beta.1+build.5"
		m.Runtime.NSGo = "0.5.0-rc.1+meta"
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})

	t.Run("nested entry and icon", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.Entry = "dist/bundle.min.js"
		m.Icon = "assets/icons/icon.png"
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})

	t.Run("one-shot no-ui entry", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.Entries = []Entry{{Code: "quick", Title: "快速处理", Mode: EntryModeNone}}
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})

	t.Run("migration entry contract", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.DataSchemaVersion = 2
		m.DataMigrationEntry = "migrate"
		m.Capabilities = []string{"plugin.storage"}
		m.Entries = []Entry{{Code: "migrate", Title: "数据迁移", Mode: EntryModeNone}}
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		parsed, err := Parse(data)
		if err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
		if parsed.DataSchemaVersion != 2 || !parsed.IsDataMigrationEntry("migrate") || parsed.IsDataMigrationEntry("other") {
			t.Fatalf("迁移清单字段未正确往返：%+v", parsed)
		}
	})

	t.Run("capability naming is not frozen", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.Capabilities = []string{"Clipboard:Read"}
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})

	t.Run("host api accepts the maximum uint32 version", func(t *testing.T) {
		t.Parallel()

		m := parseValid(t, minimalManifestJSON)
		m.HostAPIVersion = math.MaxUint32
		if err := parseManifest(t, m); err != nil {
			t.Fatalf("Parse() error = %v", err)
		}
	})
}

func TestPlanMigration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		current   uint32
		candidate Manifest
		want      MigrationPlan
		wantErr   error
	}{
		{
			name:      "same version",
			current:   2,
			candidate: Manifest{DataSchemaVersion: 2},
			want:      MigrationPlan{FromVersion: 2, ToVersion: 2},
		},
		{
			name:      "upgrade with entry",
			current:   1,
			candidate: Manifest{DataSchemaVersion: 3, DataMigrationEntry: "migrate"},
			want:      MigrationPlan{FromVersion: 1, ToVersion: 3, Entry: "migrate", Required: true},
		},
		{
			name:      "upgrade without entry",
			current:   1,
			candidate: Manifest{DataSchemaVersion: 2},
			wantErr:   ErrMigrationRequired,
		},
		{
			name:      "downgrade",
			current:   2,
			candidate: Manifest{DataSchemaVersion: 1, DataMigrationEntry: "migrate"},
			wantErr:   ErrMigrationDowngrade,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, err := PlanMigration(Manifest{DataSchemaVersion: test.current}, test.candidate)
			if !errors.Is(err, test.wantErr) {
				t.Fatalf("PlanMigration() error = %v, want %v", err, test.wantErr)
			}
			if test.wantErr == nil && got != test.want {
				t.Fatalf("PlanMigration() = %+v, want %+v", got, test.want)
			}
		})
	}
}

// TestParseCategory 约束可选分类的类型、Unicode 字符边界和原值往返。
func TestParseCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "omitted"},
		{name: "empty", value: `""`},
		{name: "published category", value: `"效率工具"`, want: "效率工具"},
		{name: "custom category", value: `"我的专属分类"`, want: "我的专属分类"},
		{name: "32 ascii characters", value: `"` + strings.Repeat("a", 32) + `"`, want: strings.Repeat("a", 32)},
		{name: "32 chinese characters", value: `"` + strings.Repeat("类", 32) + `"`, want: strings.Repeat("类", 32)},
		{name: "32 non-bmp characters", value: `"` + strings.Repeat("𠮷", 32) + `"`, want: strings.Repeat("𠮷", 32)},
		{name: "33 ascii characters", value: `"` + strings.Repeat("a", 33) + `"`, wantErr: true},
		{name: "33 chinese characters", value: `"` + strings.Repeat("类", 33) + `"`, wantErr: true},
		{name: "33 non-bmp characters", value: `"` + strings.Repeat("𠮷", 33) + `"`, wantErr: true},
		{name: "null", value: `null`, wantErr: true},
		{name: "number", value: `1`, wantErr: true},
		{name: "boolean", value: `true`, wantErr: true},
		{name: "array", value: `[]`, wantErr: true},
		{name: "object", value: `{}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data := minimalManifestJSON
			if tt.value != "" {
				data = strings.TrimSuffix(data, "}") + `, "category": ` + tt.value + "}"
			}
			m, err := Parse([]byte(data))
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidManifest) {
					t.Fatalf("Parse() error = %v, want ErrInvalidManifest", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if m.Category != tt.want {
				t.Fatalf("Category = %q, want %q", m.Category, tt.want)
			}
			encoded, err := json.Marshal(m)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			roundTrip := parseValid(t, string(encoded))
			if roundTrip.Category != tt.want {
				t.Fatalf("round-trip category = %q, want %q", roundTrip.Category, tt.want)
			}
		})
	}
}

func TestParseStrictJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data []byte
	}{
		{name: "duplicate member", data: []byte(`{"format":"nspark-plugin","format":"nspark-plugin"}`)},
		{name: "unknown official", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "official": true,`, 1))},
		{name: "unknown signature", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "signature": "x",`, 1))},
		{name: "unknown files", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "files": {},`, 1))},
		{name: "unknown source", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "source": "official",`, 1))},
		{name: "case variant member", data: []byte(strings.Replace(minimalManifestJSON, `"format":`, `"Format":`, 1))},
		{name: "trailing document", data: []byte(minimalManifestJSON + `{}`)},
		{name: "top-level array", data: []byte(`[]`)},
		{name: "top-level null", data: []byte(`null`)},
		{name: "invalid utf8", data: []byte("{\"format\":\"nspark-plugin\",\"formatVersion\":1,\"target\":\"nspark\",\"id\":\"dev.example.x\",\"name\":\"\xff\",\"version\":\"1.0.0\",\"entry\":\"bundle.js\",\"hostApiVersion\":1,\"runtime\":{\"nsgo\":\"0.5.0\"}}")},
		{name: "unpaired surrogate", data: []byte(`{"format":"nspark-plugin","formatVersion":1,"target":"nspark","id":"dev.example.x","name":"\ud800","version":"1.0.0","entry":"bundle.js","hostApiVersion":1,"runtime":{"nsgo":"0.5.0"}}`)},
		{name: "missing required entry", data: []byte(strings.Replace(minimalManifestJSON, `"entry": "bundle.js",`, ``, 1))},
		{name: "wrong type formatVersion", data: []byte(strings.Replace(minimalManifestJSON, `"formatVersion": 1`, `"formatVersion": "1"`, 1))},
		{name: "null required name", data: []byte(strings.Replace(minimalManifestJSON, `"name": "Minimal"`, `"name": null`, 1))},
		{name: "negative formatVersion", data: []byte(strings.Replace(minimalManifestJSON, `"formatVersion": 1`, `"formatVersion": -1`, 1))},
		{name: "negative data schema version", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "dataSchemaVersion": -1,`, 1))},
		{name: "data schema version overflow", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "dataSchemaVersion": 4294967296,`, 1))},
		{name: "host api version negative", data: []byte(strings.Replace(minimalManifestJSON, `"hostApiVersion": 1`, `"hostApiVersion": -1`, 1))},
		{name: "unknown runtime field", data: []byte(strings.Replace(minimalManifestJSON, `"nsgo": "0.5.0"`, `"nsgo": "0.5.0", "extra": true`, 1))},
		{name: "empty description is valid", data: []byte(strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "description": "",`, 1))},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := Parse(tt.data)
			if tt.name == "empty description is valid" {
				if err != nil {
					t.Fatalf("Parse() error = %v", err)
				}
				return
			}
			if !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("Parse() error = %v, want ErrInvalidManifest", err)
			}
		})
	}
}

func TestParseSchemaBounds(t *testing.T) {
	t.Parallel()

	valid := parseValid(t, minimalManifestJSON)

	tests := []struct {
		name   string
		mutate func(*Manifest)
	}{
		{name: "empty icon", mutate: func(m *Manifest) { m.Icon = "" }},
		{name: "too long capability", mutate: func(m *Manifest) { m.Capabilities = []string{strings.Repeat("a", maxCapabilityLength+1)} }},
		{name: "duplicate capability", mutate: func(m *Manifest) { m.Capabilities = []string{"network", "network"} }},
		{name: "empty capability", mutate: func(m *Manifest) { m.Capabilities = []string{""} }},
		{name: "too many keywords", mutate: func(m *Manifest) { m.Keywords = make([]string, maxKeywords+1) }},
		{name: "too long name", mutate: func(m *Manifest) { m.Name = strings.Repeat("名", maxNameLength+1) }},
		{name: "zero host api version", mutate: func(m *Manifest) { m.HostAPIVersion = 0 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m := valid.Clone()
			tt.mutate(&m)
			// 空 icon 字段在 omitempty 下不会编码，改用显式 JSON 覆盖。
			if tt.name == "empty icon" {
				data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`, `"format": "nspark-plugin", "icon": "",`, 1)
				if _, err := Parse([]byte(data)); !errors.Is(err, ErrInvalidManifest) {
					t.Fatalf("Parse() error = %v, want ErrInvalidManifest", err)
				}
				return
			}
			if err := parseManifest(t, m); !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("Parse() error = %v, want ErrInvalidManifest", err)
			}
		})
	}
}

func TestParseSemanticErrors(t *testing.T) {
	t.Parallel()

	valid := parseValid(t, minimalManifestJSON)

	tests := []struct {
		name   string
		mutate func(*Manifest)
		want   error
		field  string
	}{
		{name: "unsupported format", mutate: func(m *Manifest) { m.Format = "other-plugin" }, want: ErrUnsupportedFormat, field: "format"},
		{name: "unsupported format version", mutate: func(m *Manifest) { m.FormatVersion = 2 }, want: ErrUnsupportedFormatVersion, field: "formatVersion"},
		{name: "zero format version", mutate: func(m *Manifest) { m.FormatVersion = 0 }, want: ErrUnsupportedFormatVersion, field: "formatVersion"},
		{name: "unsupported target", mutate: func(m *Manifest) { m.Target = "other" }, want: ErrUnsupportedTarget, field: "target"},
		{name: "unsupported entry mode", mutate: func(m *Manifest) {
			m.Entries = []Entry{{Code: "quick", Title: "快速处理", Mode: "windowless"}}
		}, want: ErrInvalidManifest, field: "entries[0].mode"},
		{name: "none mode cannot use dynamic search", mutate: func(m *Manifest) {
			m.Entries = []Entry{{Code: "quick", Title: "快速处理", Mode: EntryModeNone, MainPush: true}}
		}, want: ErrInvalidManifest, field: "entries[0].mode"},
		{name: "migration entry requires a schema version", mutate: func(m *Manifest) {
			m.DataMigrationEntry = "migrate"
			m.Entries = []Entry{{Code: "migrate", Title: "数据迁移", Mode: EntryModeNone}}
		}, want: ErrInvalidManifest, field: "dataSchemaVersion"},
		{name: "migration entry requires storage capability", mutate: func(m *Manifest) {
			m.DataSchemaVersion = 1
			m.DataMigrationEntry = "migrate"
			m.Entries = []Entry{{Code: "migrate", Title: "数据迁移", Mode: EntryModeNone}}
		}, want: ErrMigrationStorageRequired, field: "capabilities"},
		{name: "migration entry must be declared", mutate: func(m *Manifest) {
			m.DataSchemaVersion = 1
			m.DataMigrationEntry = "migrate"
			m.Capabilities = []string{"plugin.storage"}
		}, want: ErrInvalidManifest, field: "dataMigrationEntry"},
		{name: "migration entry must be no-ui", mutate: func(m *Manifest) {
			m.DataSchemaVersion = 1
			m.DataMigrationEntry = "migrate"
			m.Capabilities = []string{"plugin.storage"}
			m.Entries = []Entry{{Code: "migrate", Title: "数据迁移"}}
		}, want: ErrInvalidManifest, field: "dataMigrationEntry"},
		{name: "migration entry cannot be dynamic", mutate: func(m *Manifest) {
			m.DataSchemaVersion = 1
			m.DataMigrationEntry = "migrate"
			m.Capabilities = []string{"plugin.storage"}
			m.Entries = []Entry{{Code: "migrate", Title: "数据迁移", Mode: EntryModeNone, MainPush: true}}
		}, want: ErrInvalidManifest, field: "entries[0].mode"},

		{name: "id single segment", mutate: func(m *Manifest) { m.ID = "example" }, want: ErrInvalidID, field: "id"},
		{name: "id uppercase", mutate: func(m *Manifest) { m.ID = "Dev.Example.x" }, want: ErrInvalidID, field: "id"},
		{name: "id empty segment", mutate: func(m *Manifest) { m.ID = "dev..example" }, want: ErrInvalidID, field: "id"},
		{name: "id trailing dot", mutate: func(m *Manifest) { m.ID = "dev.example." }, want: ErrInvalidID, field: "id"},
		{name: "id leading dot", mutate: func(m *Manifest) { m.ID = ".dev.example" }, want: ErrInvalidID, field: "id"},
		{name: "id slash", mutate: func(m *Manifest) { m.ID = "dev.example/x" }, want: ErrInvalidID, field: "id"},
		{name: "id backslash", mutate: func(m *Manifest) { m.ID = `dev.example\x` }, want: ErrInvalidID, field: "id"},
		{name: "id trailing hyphen", mutate: func(m *Manifest) { m.ID = "dev-.example" }, want: ErrInvalidID, field: "id"},
		{name: "id leading digit", mutate: func(m *Manifest) { m.ID = "1dev.example" }, want: ErrInvalidID, field: "id"},
		{name: "id leading underscore", mutate: func(m *Manifest) { m.ID = "_dev.example" }, want: ErrInvalidID, field: "id"},
		{name: "id reserved device", mutate: func(m *Manifest) { m.ID = "con.example" }, want: ErrInvalidID, field: "id"},
		{name: "id space", mutate: func(m *Manifest) { m.ID = "dev.exa mple" }, want: ErrInvalidID, field: "id"},
		{name: "id too long", mutate: func(m *Manifest) { m.ID = "dev." + strings.Repeat("a", maxIDLength) }, want: ErrInvalidID, field: "id"},

		{name: "version two segments", mutate: func(m *Manifest) { m.Version = "1.2" }, want: ErrInvalidVersion, field: "version"},
		{name: "version leading v", mutate: func(m *Manifest) { m.Version = "v1.2.3" }, want: ErrInvalidVersion, field: "version"},
		{name: "version leading uppercase v", mutate: func(m *Manifest) { m.Version = "V1.2.3" }, want: ErrInvalidVersion, field: "version"},
		{name: "version leading zero", mutate: func(m *Manifest) { m.Version = "01.2.3" }, want: ErrInvalidVersion, field: "version"},
		{name: "version four segments", mutate: func(m *Manifest) { m.Version = "1.2.3.4" }, want: ErrInvalidVersion, field: "version"},
		{name: "version empty prerelease", mutate: func(m *Manifest) { m.Version = "1.2.3-" }, want: ErrInvalidVersion, field: "version"},
		{name: "version empty build", mutate: func(m *Manifest) { m.Version = "1.2.3+" }, want: ErrInvalidVersion, field: "version"},
		{name: "version non numeric", mutate: func(m *Manifest) { m.Version = "1.2.x" }, want: ErrInvalidVersion, field: "version"},
		{name: "version trailing space", mutate: func(m *Manifest) { m.Version = "1.2.3 " }, want: ErrInvalidVersion, field: "version"},
		{name: "runtime nsgo two segments", mutate: func(m *Manifest) { m.Runtime.NSGo = "0.5" }, want: ErrInvalidVersion, field: "runtime.nsgo"},
		{name: "runtime nsgo leading v", mutate: func(m *Manifest) { m.Runtime.NSGo = "v0.5.0" }, want: ErrInvalidVersion, field: "runtime.nsgo"},

		{name: "entry absolute", mutate: func(m *Manifest) { m.Entry = "/bundle.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry drive", mutate: func(m *Manifest) { m.Entry = "C:/bundle.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry traversal", mutate: func(m *Manifest) { m.Entry = "../bundle.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry directory", mutate: func(m *Manifest) { m.Entry = "assets/bundle.js/" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry not js", mutate: func(m *Manifest) { m.Entry = "bundle.txt" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry uppercase js", mutate: func(m *Manifest) { m.Entry = "bundle.JS" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry backslash", mutate: func(m *Manifest) { m.Entry = `a\b.js` }, want: ErrInvalidPath, field: "entry"},
		{name: "entry reserved", mutate: func(m *Manifest) { m.Entry = "con.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry empty segment", mutate: func(m *Manifest) { m.Entry = "a//b.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "entry dot segment", mutate: func(m *Manifest) { m.Entry = "./bundle.js" }, want: ErrInvalidPath, field: "entry"},
		{name: "icon directory", mutate: func(m *Manifest) { m.Icon = "assets/" }, want: ErrInvalidPath, field: "icon"},
		{name: "icon absolute", mutate: func(m *Manifest) { m.Icon = "/assets/icon.png" }, want: ErrInvalidPath, field: "icon"},
		{name: "icon traversal", mutate: func(m *Manifest) { m.Icon = "../icon.png" }, want: ErrInvalidPath, field: "icon"},
		{name: "icon backslash", mutate: func(m *Manifest) { m.Icon = `a\b.png` }, want: ErrInvalidPath, field: "icon"},
		{name: "icon reserved", mutate: func(m *Manifest) { m.Icon = "con.png" }, want: ErrInvalidPath, field: "icon"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m := valid.Clone()
			tt.mutate(&m)
			err := parseManifest(t, m)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Parse() error = %v, want %v", err, tt.want)
			}

			var parseErr *ParseError
			if !errors.As(err, &parseErr) {
				t.Fatalf("Parse() error = %T, want *ParseError", err)
			}
			if parseErr.Field != tt.field {
				t.Fatalf("ParseError.Field = %q, want %q", parseErr.Field, tt.field)
			}
		})
	}
}

func TestParsePathErrorPreservesArchiveCategory(t *testing.T) {
	t.Parallel()

	m := parseValid(t, minimalManifestJSON)
	m.Entry = "../bundle.js"

	err := parseManifest(t, m)
	if !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("Parse() error = %v, want ErrInvalidPath", err)
	}
	if !errors.Is(err, archive.ErrInvalidPath) {
		t.Fatalf("Parse() error = %v, want archive.ErrInvalidPath", err)
	}

	var entryErr *archive.EntryError
	if !errors.As(err, &entryErr) {
		t.Fatalf("Parse() error = %T, want *archive.EntryError", err)
	}
}

func TestCheckCompatibility(t *testing.T) {
	t.Parallel()

	base := parseValid(t, minimalManifestJSON)
	host := Host{APIVersion: 1, NSGoVersion: "0.5.0"}

	t.Run("exact match", func(t *testing.T) {
		t.Parallel()

		if err := CheckCompatibility(base, host); err != nil {
			t.Fatalf("CheckCompatibility() error = %v", err)
		}
	})

	t.Run("unconfigured host api does not match zero", func(t *testing.T) {
		t.Parallel()

		m := base.Clone()
		m.HostAPIVersion = 0
		other := host
		other.APIVersion = 0
		if err := CheckCompatibility(m, other); !errors.Is(err, ErrIncompatibleHostAPI) {
			t.Fatalf("CheckCompatibility() error = %v, want ErrIncompatibleHostAPI", err)
		}
	})

	t.Run("host api mismatch", func(t *testing.T) {
		t.Parallel()

		other := host
		other.APIVersion = 2
		if err := CheckCompatibility(base, other); !errors.Is(err, ErrIncompatibleHostAPI) {
			t.Fatalf("CheckCompatibility() error = %v, want ErrIncompatibleHostAPI", err)
		}
	})

	t.Run("nsgo mismatch", func(t *testing.T) {
		t.Parallel()

		other := host
		other.NSGoVersion = "0.5.1"
		if err := CheckCompatibility(base, other); !errors.Is(err, ErrIncompatibleNSGo) {
			t.Fatalf("CheckCompatibility() error = %v, want ErrIncompatibleNSGo", err)
		}
	})

	t.Run("capabilities supported", func(t *testing.T) {
		t.Parallel()

		m := base.Clone()
		m.Capabilities = []string{"clipboard.read", "clipboard.write", "network"}
		other := host
		other.Capabilities = []string{"network", "clipboard.read", "clipboard.write"}
		if err := CheckCompatibility(m, other); err != nil {
			t.Fatalf("CheckCompatibility() error = %v", err)
		}
	})

	t.Run("capability missing", func(t *testing.T) {
		t.Parallel()

		m := base.Clone()
		m.Capabilities = []string{"clipboard.read"}
		other := host
		other.Capabilities = []string{"network"}
		if err := CheckCompatibility(m, other); !errors.Is(err, ErrUnsupportedCapability) {
			t.Fatalf("CheckCompatibility() error = %v, want ErrUnsupportedCapability", err)
		}
	})

	t.Run("capability exact case", func(t *testing.T) {
		t.Parallel()

		m := base.Clone()
		m.Capabilities = []string{"Network"}
		other := host
		other.Capabilities = []string{"network"}
		if err := CheckCompatibility(m, other); !errors.Is(err, ErrUnsupportedCapability) {
			t.Fatalf("CheckCompatibility() error = %v, want ErrUnsupportedCapability", err)
		}
	})
}

func TestClone(t *testing.T) {
	t.Parallel()

	original := Manifest{
		Keywords:     []string{"k1", "k2"},
		Capabilities: []string{"c1", "c2"},
		Processes:    []Process{{ID: "helper", Path: "tools/helper.exe"}},
	}

	clone := original.Clone()
	clone.Keywords[0] = "changed"
	clone.Capabilities[0] = "changed"
	clone.Processes[0].Path = "changed.exe"
	if original.Keywords[0] != "k1" || original.Capabilities[0] != "c1" || original.Processes[0].Path != "tools/helper.exe" {
		t.Fatalf("clone shares slices with original: %+v", original)
	}

	original.Keywords[1] = "changed-original"
	original.Capabilities[1] = "changed-original"
	original.Processes[0].Path = "changed-original.exe"
	if clone.Keywords[1] != "k2" || clone.Capabilities[1] != "c2" || clone.Processes[0].Path != "changed.exe" {
		t.Fatalf("original shares slices with clone: %+v", clone)
	}

	empty := (Manifest{}).Clone()
	if empty.Keywords != nil || empty.Capabilities != nil || empty.Processes != nil {
		t.Fatalf("zero value clone should keep nil slices: %+v", empty)
	}
}

func TestParseErrorText(t *testing.T) {
	t.Parallel()

	m := parseValid(t, minimalManifestJSON)
	m.Target = "other"
	err := parseManifest(t, m)

	if !strings.Contains(err.Error(), "target") || !strings.Contains(err.Error(), "nspark") {
		t.Fatalf("Parse() error = %q, want field and expected target", err)
	}
}

// TestParseSingleton 验证 singleton 为可选布尔值，缺省保持多实例。
func TestParseSingleton(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want bool
	}{
		{name: "缺省", data: []byte(minimalManifestJSON)},
		{name: "显式开启", data: []byte(strings.Replace(minimalManifestJSON,
			`"format": "nspark-plugin",`, `"format": "nspark-plugin", "singleton": true,`, 1)), want: true},
		{name: "显式关闭", data: []byte(strings.Replace(minimalManifestJSON,
			`"format": "nspark-plugin",`, `"format": "nspark-plugin", "singleton": false,`, 1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse(tc.data)
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			if parsed.Singleton != tc.want {
				t.Fatalf("Singleton = %v，期望 %v", parsed.Singleton, tc.want)
			}
		})
	}
}

func TestParseProcesses(t *testing.T) {
	data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "processes": [{"id":"indexer","path":"tools/indexer.exe","workingDirectory":"data"}],`, 1)
	parsed, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse(processes) error = %v", err)
	}
	want := []Process{{ID: "indexer", Path: "tools/indexer.exe", WorkingDirectory: "data"}}
	if !reflect.DeepEqual(parsed.Processes, want) {
		t.Fatalf("processes = %+v, want %+v", parsed.Processes, want)
	}

	for _, process := range []Process{
		{ID: "../indexer", Path: "tools/indexer.exe"},
		{ID: "indexer", Path: "../indexer.exe"},
		{ID: "indexer", Path: `C:\\indexer.exe`},
		{ID: "indexer", Path: "tools/indexer.js"},
		{ID: "indexer", Path: "tools/indexer.exe", WorkingDirectory: "../data"},
	} {
		manifestValue := parseValid(t, minimalManifestJSON)
		manifestValue.Processes = []Process{process}
		if err := parseManifest(t, manifestValue); err == nil {
			t.Errorf("invalid process declaration accepted: %+v", process)
		}
	}

	duplicate := parseValid(t, minimalManifestJSON)
	duplicate.Processes = []Process{
		{ID: "indexer", Path: "tools/one.exe"},
		{ID: "indexer", Path: "tools/two.exe"},
	}
	if err := parseManifest(t, duplicate); err == nil {
		t.Fatal("duplicate process IDs accepted")
	}
}

// TestParseEntries 验证多入口协议校验：唯一 code、文本类型与边界。
func TestParseEntries(t *testing.T) {
	base := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [
			{"code": "clock", "title": "时钟", "keywords": ["时间"]},
			{"code": "countdown", "title": "倒计时", "type": "text"}
		],`, 1)
	parsed, err := Parse([]byte(base))
	if err != nil {
		t.Fatalf("Parse(entries) error = %v", err)
	}
	if len(parsed.Entries) != 2 || parsed.Entries[0].Code != "clock" || parsed.Entries[1].Title != "倒计时" {
		t.Fatalf("entries = %+v", parsed.Entries)
	}

	for _, tc := range []struct {
		name    string
		entry   string
		invalid bool
	}{
		{name: "重复 code", entry: `{"code":"clock","title":"重复"}`, invalid: true},
		{name: "非法 code", entry: `{"code":"Clock X","title":"大写"}`, invalid: true},
		{name: "未知类型", entry: `{"code":"window","title":"窗口","type":"window"}`, invalid: true},
		{name: "标题为空", entry: `{"code":"empty","title":"  "}`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
				`"format": "nspark-plugin", "entries": [{"code":"clock","title":"时钟"},`+tc.entry+`],`, 1)
			_, err := Parse([]byte(data))
			if tc.invalid && err == nil {
				t.Fatal("非法入口未被拒绝")
			}
		})
	}
}

// TestParseEntryParams 验证入口静态参数为短字符串映射且拒绝超限值。
func TestParseEntryParams(t *testing.T) {
	data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [{"code":"clock","title":"时钟","params":{"mode":"compact"}}],`, 1)
	parsed, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse(params) error = %v", err)
	}
	if len(parsed.Entries) != 1 || parsed.Entries[0].Params["mode"] != "compact" {
		t.Fatalf("params = %+v", parsed.Entries)
	}

	long := strings.Repeat("x", maxParamValueLength+1)
	data = strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [{"code":"clock","title":"时钟","params":{"mode":"`+long+`"}}],`, 1)
	if _, err := Parse([]byte(data)); err == nil {
		t.Fatal("超长参数未被拒绝")
	}
}

// TestParseEntryMainPush 验证入口可声明动态搜索标记。
func TestParseEntryMainPush(t *testing.T) {
	data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [{"code":"quick","title":"快速结果","mainPush":true}],`, 1)
	parsed, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse(mainPush) error = %v", err)
	}
	if len(parsed.Entries) != 1 || !parsed.Entries[0].MainPush {
		t.Fatalf("entries = %+v", parsed.Entries)
	}
}

// TestParseImageAndFilesEntries 验证 img/files 入口及文件规则边界。
func TestParseImageAndFilesEntries(t *testing.T) {
	data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [
			{"code":"ocr","title":"识别截图","type":"img"},
			{"code":"archive","title":"压缩文件","type":"files","match":"/^backup-/i","extensions":["zip","tar"],"minLength":1,"maxLength":3}
		],`, 1)
	parsed, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse(img/files) error = %v", err)
	}
	if len(parsed.Entries) != 2 || parsed.Entries[0].Type != "img" ||
		len(parsed.Entries[1].Extensions) != 2 || parsed.Entries[1].MaxLength != 3 || parsed.Entries[1].Match != "/^backup-/i" {
		t.Fatalf("entries = %+v", parsed.Entries)
	}

	for _, bad := range []string{
		`{"code":"bad","title":"x","type":"files","extensions":["zip","zip"]}`,
		`{"code":"bad","title":"x","type":"files","extensions":[".zip"]}`,
		`{"code":"bad","title":"x","type":"files","fileType":"link"}`,
		`{"code":"bad","title":"x","type":"files","match":""}`,
		`{"code":"bad","title":"x","type":"files","match":"  "}`,
		`{"code":"bad","title":"x","type":"files","match":"("}`,
		`{"code":"bad","title":"x","type":"files","match":"/zip/q"}`,
		`{"code":"bad","title":"x","type":"files","match":"` + strings.Repeat("a", maxRegexLength+1) + `"}`,
		`{"code":"bad","title":"x","type":"text","match":"zip"}`,
		`{"code":"bad","title":"x","type":"files","minLength":5,"maxLength":2}`,
		`{"code":"bad","title":"x","type":"img","extensions":["png"]}`,
		`{"code":"bad","title":"x","type":"window"}`,
	} {
		data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
			`"format": "nspark-plugin", "entries": [`+bad+`],`, 1)
		if _, err := Parse([]byte(data)); err == nil {
			t.Fatalf("非法入口未被拒绝：%s", bad)
		}
	}
}

func TestEntryMatchesFileNames(test *testing.T) {
	entry := Entry{Type: "files", Match: "/^backup-/i", Extensions: []string{"zip"}, MinLength: 2}
	archive := FileInfo{Name: "Backup-01.ZIP"}
	for _, scenario := range []struct {
		name  string
		files []FileInfo
		want  bool
	}{
		{"文件和目录名称均匹配", []FileInfo{archive, {Name: "backup-昨天", IsDirectory: true}}, true},
		{"目录仍需匹配名称", []FileInfo{archive, {Name: "昨天", IsDirectory: true}}, false},
		{"每个文件均需匹配", []FileInfo{archive, {Name: "other.zip"}}, false},
		{"扩展名仍需匹配", []FileInfo{archive, {Name: "backup-02.txt"}}, false},
		{"数量仍需匹配", []FileInfo{archive}, false},
	} {
		if got := entry.MatchesFiles(scenario.files); got != scenario.want {
			test.Errorf("%s：MatchesFiles() = %v", scenario.name, got)
		}
	}
	if (Entry{Type: "files", Match: "("}).MatchesFiles([]FileInfo{archive}) {
		test.Fatal("无效名称正则不应匹配")
	}
}

// TestParseRegexAndOverEntries 验证 regex/over 内容入口字段与表达式校验。
func TestParseRegexAndOverEntries(t *testing.T) {
	data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
		`"format": "nspark-plugin", "entries": [
			{"code":"url","title":"打开网址","type":"regex","regex":"/^https?:\\/\\//i"},
			{"code":"text","title":"处理文本","type":"over","maxLength":40,"exclude":"/password/i"}
		],`, 1)
	parsed, err := Parse([]byte(data))
	if err != nil {
		t.Fatalf("Parse(regex/over) error = %v", err)
	}
	if len(parsed.Entries) != 2 || parsed.Entries[0].Type != "regex" ||
		parsed.Entries[0].Regex != `/^https?:\/\//i` || parsed.Entries[1].Exclude != "/password/i" ||
		parsed.Entries[1].MaxLength != 40 {
		t.Fatalf("entries = %+v", parsed.Entries)
	}

	for _, bad := range []string{
		`{"code":"bad","title":"x","type":"regex"}`,
		`{"code":"bad","title":"x","type":"regex","regex":"  "}`,
		`{"code":"bad","title":"x","type":"regex","regex":"("}`,
		`{"code":"bad","title":"x","type":"regex","regex":"/abc/q"}`,
		`{"code":"bad","title":"x","type":"regex","regex":".+","maxLength":40}`,
		`{"code":"bad","title":"x","type":"text","regex":".+"}`,
		`{"code":"bad","title":"x","type":"over","exclude":"("}`,
		`{"code":"bad","title":"x","type":"text","exclude":"x"}`,
		`{"code":"bad","title":"x","type":"regex","regex":"` + strings.Repeat("a", maxRegexLength+1) + `"}`,
	} {
		data := strings.Replace(minimalManifestJSON, `"format": "nspark-plugin",`,
			`"format": "nspark-plugin", "entries": [`+bad+`],`, 1)
		if _, err := Parse([]byte(data)); err == nil {
			t.Fatalf("非法内容入口未被拒绝：%s", bad)
		}
	}
}

// TestEntryContentMatching 验证图片与文件上下文匹配语义。
func TestEntryContentMatching(t *testing.T) {
	if !(Entry{Type: "img"}).MatchesImage(true) || (Entry{Type: "img"}).MatchesImage(false) {
		t.Fatal("图片入口匹配错误")
	}
	if !(Entry{Type: "files"}).MatchesFiles([]FileInfo{{Name: "a.txt"}, {Name: "b"}}) {
		t.Fatal("默认 files 应接受普通文件")
	}
	if (Entry{Type: "files", FileType: "directory"}).MatchesFiles([]FileInfo{{Name: "a.txt"}}) {
		t.Fatal("directory 入口不应接受文件")
	}
	if (Entry{Type: "files", Extensions: []string{"zip"}}).MatchesFiles([]FileInfo{{Name: "a.txt"}}) {
		t.Fatal("扩展名不匹配仍被接受")
	}
	if !(Entry{Type: "files", Extensions: []string{"zip"}}).MatchesFiles([]FileInfo{{Name: "A.ZIP"}}) {
		t.Fatal("扩展名应大小写不敏感")
	}
	if (Entry{Type: "files", Extensions: []string{"zip"}}).MatchesFiles([]FileInfo{{Name: "folder", IsDirectory: true}}) != true {
		t.Fatal("目录应跳过扩展名过滤")
	}
	if (Entry{Type: "files", MaxLength: 1}).MatchesFiles([]FileInfo{{Name: "a"}, {Name: "b"}}) {
		t.Fatal("数量上限未生效")
	}
}
