package catalog

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// validTx 是 26 位大写 RFC 4648 Base32 文本，字母 A-Z 均在允许字符集内。
const validTx = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// validManifestJSON 是最小的合法插件清单；保持单行便于在记录 JSON 中定位替换。
const validManifestJSON = `{"format":"nspark-plugin","formatVersion":1,"target":"nspark","id":"dev.example.minimal","name":"Minimal","version":"0.1.0","entry":"bundle.js","hostApiVersion":1,"runtime":{"nsgo":"0.5.0"}}`

// validDirectory 是合法记录对应的规范版本目录。
const validDirectory = "dev.example.minimal/versions/0.1.0-" + validTx

// validRecordJSON 是合法的本地来源记录。
const validRecordJSON = `{
  "formatVersion": 1,
  "transactionId": "` + validTx + `",
  "directory": "` + validDirectory + `",
  "enabled": false,
  "source": {"kind": "local", "name": "example.nspp"},
  "manifest": ` + validManifestJSON + `
}`

// mutateJSON 在合法记录 JSON 中替换首个匹配片段。
func mutateJSON(t *testing.T, old, new string) []byte {
	t.Helper()
	if !strings.Contains(validRecordJSON, old) {
		t.Fatalf("validRecordJSON does not contain %q", old)
	}

	return []byte(strings.Replace(validRecordJSON, old, new, 1))
}

// mutateJSONAll 在合法记录 JSON 中替换全部匹配片段，便于同步修改目录中的事务 ID。
func mutateJSONAll(t *testing.T, old, new string) []byte {
	t.Helper()
	if !strings.Contains(validRecordJSON, old) {
		t.Fatalf("validRecordJSON does not contain %q", old)
	}

	return []byte(strings.ReplaceAll(validRecordJSON, old, new))
}

// testRecord 构造一条通过语义校验的本地记录。
func testRecord(id, version, transactionID string, enabled bool) Record {
	directory, err := VersionDirectory(id, version, transactionID)
	if err != nil {
		panic(err)
	}

	return Record{
		FormatVersion: RecordFormatVersion,
		TransactionID: transactionID,
		Directory:     directory,
		Enabled:       enabled,
		Source:        Source{Kind: SourceLocal, Name: "example.nspp"},
		Manifest: manifest.Manifest{
			Format:         manifest.Format,
			FormatVersion:  manifest.FormatVersion,
			Target:         manifest.Target,
			ID:             id,
			Name:           "Minimal",
			Version:        version,
			Entry:          "bundle.js",
			Keywords:       []string{"keyword"},
			HostAPIVersion: 1,
			Runtime:        manifest.Runtime{NSGo: "0.5.0"},
		},
	}
}

func TestParseValid(t *testing.T) {
	t.Parallel()

	record, err := Parse([]byte(validRecordJSON))
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if record.FormatVersion != RecordFormatVersion {
		t.Fatalf("FormatVersion = %d, want %d", record.FormatVersion, RecordFormatVersion)
	}
	if record.TransactionID != validTx || record.Directory != validDirectory {
		t.Fatalf("unexpected identity: %+v", record)
	}
	if record.Enabled {
		t.Fatal("Enabled = true, want false")
	}
	if record.Source != (Source{Kind: SourceLocal, Name: "example.nspp"}) {
		t.Fatalf("Source = %+v", record.Source)
	}
	if record.Manifest.ID != "dev.example.minimal" || record.Manifest.Version != "0.1.0" {
		t.Fatalf("Manifest identity = %+v", record.Manifest)
	}

	enabled, err := Parse(mutateJSON(t, `"enabled": false`, `"enabled": true`))
	if err != nil {
		t.Fatalf("Parse(enabled) error = %v", err)
	}
	if !enabled.Enabled {
		t.Fatal("Enabled = false, want true")
	}
}

func TestParseStrictJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data []byte
	}{
		{
			name: "duplicate member",
			data: mutateJSON(t, `"enabled": false,`, `"enabled": false, "enabled": true,`),
		},
		{
			name: "unknown top-level member",
			data: mutateJSON(t, `"enabled": false,`, `"enabled": false, "extra": 1,`),
		},
		{
			name: "trailing document",
			data: append([]byte(validRecordJSON), []byte(` {}`)...),
		},
		{
			name: "wrong field type",
			data: mutateJSON(t, `"formatVersion": 1`, `"formatVersion": "1"`),
		},
		{
			name: "missing required field",
			data: mutateJSON(t, `  "enabled": false,`+"\n", ``),
		},
		{
			name: "invalid utf-8",
			data: mutateJSON(t, `"Minimal"`, "\"\xff\""),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if _, err := Parse(test.data); !errors.Is(err, ErrInvalidRecord) {
				t.Fatalf("Parse() error = %v, want ErrInvalidRecord", err)
			}
		})
	}
}

func TestParseUnsupportedFormatVersion(t *testing.T) {
	t.Parallel()

	for _, version := range []string{"0", "2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()

			_, err := Parse(mutateJSON(t, `"formatVersion": 1`, `"formatVersion": `+version))
			if !errors.Is(err, ErrUnsupportedFormatVersion) {
				t.Fatalf("Parse() error = %v, want ErrUnsupportedFormatVersion", err)
			}
		})
	}
}

func TestParseUnsupportedSource(t *testing.T) {
	t.Parallel()

	_, err := Parse(mutateJSON(t, `"kind": "local"`, `"kind": "market"`))
	if !errors.Is(err, ErrUnsupportedSource) {
		t.Fatalf("Parse() error = %v, want ErrUnsupportedSource", err)
	}
}

func TestParseMarketSources(t *testing.T) {
	for _, kind := range []string{SourceOfficial, SourceThirdParty} {
		record := testRecord("dev.example.minimal", "0.1.0", validTx, false)
		record.Source = Source{Kind: kind, Name: "owner/repository"}
		data, err := Encode(record)
		if err != nil {
			t.Fatalf("Encode(%q) error = %v", kind, err)
		}
		parsed, err := Parse(data)
		if err != nil {
			t.Fatalf("Parse(%q) error = %v", kind, err)
		}
		if parsed.Source != record.Source {
			t.Fatalf("Parse(%q) source = %+v, want %+v", kind, parsed.Source, record.Source)
		}
	}
}

func TestValidateMarketSourceRejectsURLsAndPaths(t *testing.T) {
	for _, source := range []Source{
		{Kind: SourceOfficial, Name: "https://github.com/owner/repository"},
		{Kind: SourceThirdParty, Name: `C:\\plugins\\package.nspp`},
		{Kind: SourceOfficial, Name: "owner/repository?ref=main"},
	} {
		if err := ValidateSource(source); !errors.Is(err, ErrInvalidSourceName) {
			t.Errorf("ValidateSource(%+v) error = %v, want ErrInvalidSourceName", source, err)
		}
	}
}

func TestParseInvalidSourceName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		json string
	}{
		{name: "empty", json: `""`},
		{name: "windows absolute", json: `"C:\\tools\\example.nspp"`},
		{name: "relative traversal", json: `"../example.nspp"`},
		{name: "sub path", json: `"sub/example.nspp"`},
		{name: "reserved device name", json: `"CON.nspp"`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := Parse(mutateJSON(t, `"name": "example.nspp"`, `"name": `+test.json))
			if !errors.Is(err, ErrInvalidSourceName) {
				t.Fatalf("Parse() error = %v, want ErrInvalidSourceName", err)
			}
		})
	}
}

func TestParseInvalidTransactionID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tx   string
	}{
		{name: "too short", tx: "ABC"},
		{name: "too long", tx: validTx + "A"},
		{name: "lowercase", tx: strings.ToLower(validTx)},
		{name: "contains zero", tx: validTx[:25] + "0"},
		{name: "contains eight", tx: validTx[:25] + "8"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := Parse(mutateJSONAll(t, validTx, test.tx))
			if !errors.Is(err, ErrInvalidRecord) {
				t.Fatalf("Parse() error = %v, want ErrInvalidRecord", err)
			}
		})
	}
}

func TestParseDirectoryMismatch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		directory string
	}{
		{name: "empty", directory: ""},
		{name: "wrong version", directory: "dev.example.minimal/versions/0.2.0-" + validTx},
		{name: "absolute path", directory: "C:/outside"},
		{name: "backslash path", directory: `dev.example.minimal\\versions\\0.1.0-` + validTx},
		{name: "unrelated directory", directory: "some/other/path"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := Parse(mutateJSON(t, `"`+validDirectory+`"`, `"`+test.directory+`"`))
			if !errors.Is(err, ErrInvalidDirectory) {
				t.Fatalf("Parse() error = %v, want ErrInvalidDirectory", err)
			}
		})
	}
}

func TestParseManifestErrors(t *testing.T) {
	t.Parallel()

	t.Run("invalid id", func(t *testing.T) {
		t.Parallel()

		_, err := Parse(mutateJSON(t, `"id":"dev.example.minimal"`, `"id":"Dev.Example.Minimal"`))
		if !errors.Is(err, manifest.ErrInvalidID) {
			t.Fatalf("Parse() error = %v, want manifest.ErrInvalidID", err)
		}
	})

	t.Run("invalid version", func(t *testing.T) {
		t.Parallel()

		_, err := Parse(mutateJSON(t, `"version":"0.1.0"`, `"version":"1.0"`))
		if !errors.Is(err, manifest.ErrInvalidVersion) {
			t.Fatalf("Parse() error = %v, want manifest.ErrInvalidVersion", err)
		}
	})

	t.Run("unknown manifest member", func(t *testing.T) {
		t.Parallel()

		_, err := Parse(mutateJSON(t, `"entry":"bundle.js"`, `"entry":"bundle.js","extra":true`))
		if !errors.Is(err, manifest.ErrInvalidManifest) {
			t.Fatalf("Parse() error = %v, want manifest.ErrInvalidManifest", err)
		}
	})

	t.Run("missing manifest", func(t *testing.T) {
		t.Parallel()

		_, err := Parse(mutateJSON(t, `"manifest": `+validManifestJSON, `"manifest": null`))
		if !errors.Is(err, ErrInvalidRecord) {
			t.Fatalf("Parse() error = %v, want ErrInvalidRecord", err)
		}
	})
}

func TestEncode(t *testing.T) {
	t.Parallel()

	record := testRecord("dev.example.minimal", "0.1.0", validTx, false)

	data, err := Encode(record)
	if err != nil {
		t.Fatalf("Encode() error = %v", err)
	}

	parsed, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse(Encode()) error = %v", err)
	}
	if !reflect.DeepEqual(record, parsed) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", parsed, record)
	}

	again, err := Encode(record)
	if err != nil {
		t.Fatalf("Encode() second call error = %v", err)
	}
	if !bytes.Equal(data, again) {
		t.Fatalf("Encode() is not deterministic:\n%s\n%s", data, again)
	}

	record.FormatVersion = 2
	if _, err := Encode(record); !errors.Is(err, ErrUnsupportedFormatVersion) {
		t.Fatalf("Encode(invalid) error = %v, want ErrUnsupportedFormatVersion", err)
	}

	// Encode 必须拒绝 schema 会拒绝的超长来源名，避免产出 Parse 不接受的内容。
	overlong := testRecord("dev.example.minimal", "0.1.0", validTx, false)
	overlong.Source.Name = strings.Repeat("a", maxSourceNameLength+1)
	if _, err := Encode(overlong); !errors.Is(err, ErrInvalidSourceName) {
		t.Fatalf("Encode(overlong name) error = %v, want ErrInvalidSourceName", err)
	}
}

func TestVersionDirectory(t *testing.T) {
	t.Parallel()

	directory, err := VersionDirectory("dev.example.minimal", "0.1.0", validTx)
	if err != nil {
		t.Fatalf("VersionDirectory() error = %v", err)
	}
	if directory != validDirectory {
		t.Fatalf("VersionDirectory() = %q, want %q", directory, validDirectory)
	}

	tests := []struct {
		name string
		id   string
		ver  string
		tx   string
		want error
	}{
		{name: "empty id", id: "", ver: "0.1.0", tx: validTx, want: ErrInvalidDirectory},
		{name: "uppercase id", id: "Dev.Example.Minimal", ver: "0.1.0", tx: validTx, want: ErrInvalidDirectory},
		{name: "id with separator", id: "dev/example", ver: "0.1.0", tx: validTx, want: ErrInvalidDirectory},
		{name: "empty version", id: "dev.example.minimal", ver: "", tx: validTx, want: ErrInvalidDirectory},
		{name: "short version", id: "dev.example.minimal", ver: "1.0", tx: validTx, want: ErrInvalidDirectory},
		{name: "leading v version", id: "dev.example.minimal", ver: "v1.0.0", tx: validTx, want: ErrInvalidDirectory},
		{name: "version with separator", id: "dev.example.minimal", ver: "1.0.0/x", tx: validTx, want: ErrInvalidDirectory},
		{name: "empty transaction", id: "dev.example.minimal", ver: "0.1.0", tx: "", want: ErrInvalidTransactionID},
		{name: "short transaction", id: "dev.example.minimal", ver: "0.1.0", tx: "ABC", want: ErrInvalidTransactionID},
		{name: "lowercase transaction", id: "dev.example.minimal", ver: "0.1.0", tx: strings.ToLower(validTx), want: ErrInvalidTransactionID},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := VersionDirectory(test.id, test.ver, test.tx)
			if !errors.Is(err, test.want) {
				t.Fatalf("VersionDirectory() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestRecordCloneIsolation(t *testing.T) {
	t.Parallel()

	original := Record{
		Manifest: manifest.Manifest{
			Keywords:     []string{"keyword"},
			Capabilities: []string{"clipboard.read"},
		},
	}

	clone := original.Clone()
	clone.Manifest.Keywords[0] = "changed"
	clone.Manifest.Capabilities[0] = "changed"

	if original.Manifest.Keywords[0] != "keyword" {
		t.Fatalf("original keywords mutated: %v", original.Manifest.Keywords)
	}
	if original.Manifest.Capabilities[0] != "clipboard.read" {
		t.Fatalf("original capabilities mutated: %v", original.Manifest.Capabilities)
	}
}
