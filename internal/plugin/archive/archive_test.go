package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"testing"
)

// zipEntrySpec 描述测试用 ZIP 条目。
type zipEntrySpec struct {
	name   string
	mode   fs.FileMode
	method uint16
	data   []byte
}

// buildZip 用标准库写入器生成内存 ZIP。
func buildZip(t *testing.T, specs ...zipEntrySpec) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)

	for _, spec := range specs {
		header := &zip.FileHeader{Name: spec.name, Method: spec.method}
		if spec.mode != 0 {
			header.SetMode(spec.mode)
		}

		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("CreateHeader(%q) error = %v", spec.name, err)
		}
		if len(spec.data) > 0 {
			if _, err := file.Write(spec.data); err != nil {
				t.Fatalf("write %q error = %v", spec.name, err)
			}
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	return buf.Bytes()
}

// buildRawZip 用 CreateRaw 生成不带数据描述符的 Store 条目，便于构造
// 期望 CRC 为 0 等标准写入器不会产生的边界情况。
func buildRawZip(t *testing.T, name string, payload []byte, crc uint32) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)

	header := &zip.FileHeader{
		Name:               name,
		Method:             zip.Store,
		CRC32:              crc,
		CompressedSize64:   uint64(len(payload)),
		UncompressedSize64: uint64(len(payload)),
	}
	header.Flags &^= 0x8

	file, err := writer.CreateRaw(header)
	if err != nil {
		t.Fatalf("CreateRaw(%q) error = %v", name, err)
	}
	if len(payload) > 0 {
		if _, err := file.Write(payload); err != nil {
			t.Fatalf("write raw %q error = %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close raw ZIP writer error = %v", err)
	}

	return buf.Bytes()
}

// buildRawDirWithData 生成声明了解压数据的目录条目，用于验证目录数据拒绝。
func buildRawDirWithData(t *testing.T, name string, size uint64) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)

	header := &zip.FileHeader{
		Name:               name,
		Method:             zip.Store,
		CompressedSize64:   size,
		UncompressedSize64: size,
	}
	header.Flags &^= 0x8

	if _, err := writer.CreateRaw(header); err != nil {
		t.Fatalf("CreateRaw(%q) error = %v", name, err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close raw directory ZIP error = %v", err)
	}

	return buf.Bytes()
}

// testLimits 返回足以通过正常测试、接近默认的显式限额。
func testLimits(size int) Limits {
	return Limits{
		ArchiveBytes:       int64(size) + 1024,
		DirectoryReadBytes: 1 << 20,
		Entries:            64,
		PathBytes:          512,
		Depth:              16,
		FileBytes:          1 << 20,
		TotalBytes:         1 << 20,
		CompressionRatio:   1000,
	}
}

// openArchive 在测试中打开归档，失败即终止。
func openArchive(t *testing.T, data []byte, limits Limits) *Archive {
	t.Helper()

	archive, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	return archive
}

// buildZIP64Envelope 把普通 ZIP 的 EOCD 替换成引用同一中央目录的 ZIP64 结束结构。
func buildZIP64Envelope(t *testing.T, data []byte) []byte {
	t.Helper()

	end := findEOCDForTest(data)
	if end < 0 {
		t.Fatal("EOCD not found")
	}
	commentLen := int(binary.LittleEndian.Uint16(data[end+20 : end+22]))
	if end+zipEndOfCentralDirLen+commentLen != len(data) {
		t.Fatal("EOCD is not at archive end")
	}

	entries := uint64(binary.LittleEndian.Uint16(data[end+10 : end+12]))
	directorySize := uint64(binary.LittleEndian.Uint32(data[end+12 : end+16]))
	directoryOffset := uint64(binary.LittleEndian.Uint32(data[end+16 : end+20]))

	var zip64 bytes.Buffer
	zip64.Write(data[:end])
	zip64Offset := uint64(zip64.Len())
	zip64.Write([]byte{'P', 'K', 0x06, 0x06})
	_ = binary.Write(&zip64, binary.LittleEndian, uint64(zip64EndRecordSize))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(45))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(45))
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(0))
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(0))
	_ = binary.Write(&zip64, binary.LittleEndian, entries)
	_ = binary.Write(&zip64, binary.LittleEndian, entries)
	_ = binary.Write(&zip64, binary.LittleEndian, directorySize)
	_ = binary.Write(&zip64, binary.LittleEndian, directoryOffset)

	zip64.Write([]byte{'P', 'K', 0x06, 0x07})
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(0))
	_ = binary.Write(&zip64, binary.LittleEndian, zip64Offset)
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(1))
	zip64.Write([]byte{'P', 'K', 0x05, 0x06})
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(0))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(0))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(0xffff))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(0xffff))
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(0xffffffff))
	_ = binary.Write(&zip64, binary.LittleEndian, uint32(0xffffffff))
	_ = binary.Write(&zip64, binary.LittleEndian, uint16(0))

	return zip64.Bytes()
}

func findEOCDForTest(data []byte) int {
	for i := len(data) - zipEndOfCentralDirLen; i >= 0; i-- {
		if bytes.Equal(data[i:i+4], []byte{'P', 'K', 0x05, 0x06}) &&
			i+zipEndOfCentralDirLen+int(binary.LittleEndian.Uint16(data[i+20:i+22])) == len(data) {
			return i
		}
	}

	return -1
}

var (
	testCentralDirSignature  = []byte{'P', 'K', 1, 2}
	testLocalHeaderSignature = []byte{'P', 'K', 3, 4}
)

// patchFirstHeader 在首个中央目录头和本地文件头中修改字段。
func patchFirstHeader(t *testing.T, data []byte, centralOffset, localOffset int, patch func([]byte)) {
	t.Helper()

	central := bytes.Index(data, testCentralDirSignature)
	if central < 0 {
		t.Fatal("central directory signature not found")
	}
	local := bytes.Index(data, testLocalHeaderSignature)
	if local < 0 {
		t.Fatal("local header signature not found")
	}

	patch(data[central+centralOffset:])
	patch(data[local+localOffset:])
}

func TestOpenRejectsInvalidLimits(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	base := testLimits(len(data))

	tests := []struct {
		name   string
		mutate func(*Limits)
	}{
		{name: "archive bytes", mutate: func(l *Limits) { l.ArchiveBytes = 0 }},
		{name: "directory read bytes", mutate: func(l *Limits) { l.DirectoryReadBytes = 0 }},
		{name: "entries", mutate: func(l *Limits) { l.Entries = 0 }},
		{name: "path bytes", mutate: func(l *Limits) { l.PathBytes = 0 }},
		{name: "depth", mutate: func(l *Limits) { l.Depth = 0 }},
		{name: "file bytes", mutate: func(l *Limits) { l.FileBytes = 0 }},
		{name: "total bytes", mutate: func(l *Limits) { l.TotalBytes = 0 }},
		{name: "compression ratio", mutate: func(l *Limits) { l.CompressionRatio = 0 }},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			limits := base
			tt.mutate(&limits)

			_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
			if !errors.Is(err, ErrInvalidLimits) {
				t.Fatalf("Open() error = %v, want ErrInvalidLimits", err)
			}
		})
	}
}

func TestOpenRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	limits := testLimits(16)

	if _, err := Open(context.Background(), nil, 16, limits); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("Open(nil) error = %v, want ErrInvalidArchive", err)
	}
	if _, err := Open(context.Background(), bytes.NewReader(nil), 0, limits); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("Open(size=0) error = %v, want ErrInvalidArchive", err)
	}
}

func TestOpenRejectsPhysicalSize(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	limits := testLimits(len(data))
	limits.ArchiveBytes = int64(len(data)) - 1

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
	}
}

func TestOpenAcceptsZIP64Envelope(t *testing.T) {
	t.Parallel()

	data := buildZIP64Envelope(t, buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")}))
	archive := openArchive(t, data, testLimits(len(data)))
	if got, ok := archive.FileSize("a.txt"); !ok || got != 1 {
		t.Fatalf("FileSize(a.txt) = (%d, %v), want (1, true)", got, ok)
	}
}

func TestOpenRejectsZIP64EntryLimitBeforeParsing(t *testing.T) {
	t.Parallel()

	data := buildZIP64Envelope(t, buildZip(t,
		zipEntrySpec{name: "a.txt", data: []byte("a")},
		zipEntrySpec{name: "b.txt", data: []byte("b")},
	))
	limits := testLimits(len(data))
	limits.Entries = 1

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
	}
	var limitErr *LimitError
	if !errors.As(err, &limitErr) || limitErr.Limit != "entries" || limitErr.Value != 2 {
		t.Fatalf("Open() error = %v, want entries limit value 2", err)
	}
}

func TestOpenRejectsZIP64DirectoryRange(t *testing.T) {
	t.Parallel()

	base := buildZIP64Envelope(t, buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")}))
	signature := []byte{'P', 'K', 0x06, 0x06}
	zip64Offset := bytes.Index(base, signature)
	if zip64Offset < 0 {
		t.Fatal("ZIP64 end record not found")
	}

	tests := []struct {
		name   string
		offset int
	}{
		{name: "directory size", offset: 40},
		{name: "directory offset", offset: 48},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data := append([]byte(nil), base...)
			binary.LittleEndian.PutUint64(data[zip64Offset+tt.offset:], ^uint64(0))

			_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
			if !errors.Is(err, ErrCorruptArchive) {
				t.Fatalf("Open() error = %v, want ErrCorruptArchive", err)
			}
		})
	}
}

func TestOpenIgnoresTruncatedEOCDSignature(t *testing.T) {
	t.Parallel()

	data := []byte{'P', 'K', 0x05, 0x06, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 0xff}
	if got := findEndOfCentralDirectories(data); len(got) != 0 {
		t.Fatalf("findEndOfCentralDirectories() = %v, want no complete candidates", got)
	}
}

func TestOpenAcceptsEOCDSignatureInsideComment(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	file, err := writer.Create("a.txt")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := file.Write([]byte("a")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	comment := append([]byte{'P', 'K', 0x05, 0x06}, make([]byte, 18)...)
	if err := writer.SetComment(string(comment)); err != nil {
		t.Fatalf("SetComment() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if _, err := Open(context.Background(), bytes.NewReader(buf.Bytes()), int64(buf.Len()), testLimits(buf.Len())); err != nil {
		t.Fatalf("Open() error = %v, want nil", err)
	}
}

func TestOpenFindsEOCDBeyondInitialTailWindow(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	file, err := writer.Create("a.txt")
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := file.Write([]byte("a")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	comment := make([]byte, 2000)
	copy(comment, []byte{'P', 'K', 0x05, 0x06})
	if err := writer.SetComment(string(comment)); err != nil {
		t.Fatalf("SetComment() error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	if _, err := Open(context.Background(), bytes.NewReader(buf.Bytes()), int64(buf.Len()), testLimits(buf.Len())); err != nil {
		t.Fatalf("Open() error = %v, want nil", err)
	}
}

func TestOpenRejectsDirectoryReadBudget(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	limits := testLimits(len(data))
	limits.DirectoryReadBytes = 1

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
	if !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
	}
}

func TestOpenRejectsLimitExceeded(t *testing.T) {
	t.Parallel()

	t.Run("entries", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t,
			zipEntrySpec{name: "a.txt", data: []byte("a")},
			zipEntrySpec{name: "b.txt", data: []byte("b")},
		)
		limits := testLimits(len(data))
		limits.Entries = 1

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("path bytes", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t, zipEntrySpec{name: "manifest.json", data: []byte("{}")})
		limits := testLimits(len(data))
		limits.PathBytes = 5

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("depth", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t, zipEntrySpec{name: "a/b.txt", data: []byte("a")})
		limits := testLimits(len(data))
		limits.Depth = 1

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("file bytes", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("hello")})
		limits := testLimits(len(data))
		limits.FileBytes = 2

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("total bytes", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t,
			zipEntrySpec{name: "a.txt", data: []byte("hello")},
			zipEntrySpec{name: "b.txt", data: []byte("world")},
		)
		limits := testLimits(len(data))
		limits.TotalBytes = 5

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("compression ratio", func(t *testing.T) {
		t.Parallel()

		data := buildZip(t, zipEntrySpec{
			name:   "repeat.txt",
			method: zip.Deflate,
			data:   bytes.Repeat([]byte("A"), 10000),
		})
		limits := testLimits(len(data))
		limits.CompressionRatio = 1

		_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), limits)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
		}
	})
}

func TestOpenRejectsPrefixedArchive(t *testing.T) {
	t.Parallel()

	inner := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	data := append([]byte("JUNK"), inner...)

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Open() error = %v, want ErrCorruptArchive", err)
	}
}

func TestOpenRejectsSizeBeyondSource(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	size := int64(len(data)) + 64

	_, err := Open(context.Background(), bytes.NewReader(data), size, testLimits(int(size)))
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Open() error = %v, want ErrCorruptArchive", err)
	}
}

func TestOpenRejectsNonZip(t *testing.T) {
	t.Parallel()

	data := []byte("this is not a zip archive")

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Open() error = %v, want ErrCorruptArchive", err)
	}
}

func TestOpenRejectsUnsupportedMethod(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	// 压缩方法位于中央目录偏移 10、本地文件头偏移 8；12 为 BZIP2。
	patchFirstHeader(t, data, 10, 8, func(b []byte) {
		binary.LittleEndian.PutUint16(b, 12)
	})

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, ErrUnsupportedArchive) {
		t.Fatalf("Open() error = %v, want ErrUnsupportedArchive", err)
	}
}

func TestOpenRejectsEncryptedEntry(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	// 通用标志位位于中央目录偏移 8、本地文件头偏移 6；bit 0 表示加密。
	patchFirstHeader(t, data, 8, 6, func(b []byte) {
		binary.LittleEndian.PutUint16(b, binary.LittleEndian.Uint16(b)|0x1)
	})

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, ErrUnsupportedArchive) {
		t.Fatalf("Open() error = %v, want ErrUnsupportedArchive", err)
	}
}

func TestOpenRejectsDirectoryWithData(t *testing.T) {
	t.Parallel()

	data := buildRawDirWithData(t, "dir/", 5)

	_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Open() error = %v, want ErrCorruptArchive", err)
	}
}

func TestOpenRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		entry string
	}{
		{name: "parent traversal", entry: "../evil.txt"},
		{name: "absolute path", entry: "/etc/passwd"},
		{name: "drive path", entry: "C:/evil.txt"},
		{name: "backslash separator", entry: `assets\icon.png`},
		{name: "reserved device name", entry: "CON.txt"},
		{name: "empty segment", entry: "assets//icon.png"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data := buildZip(t, zipEntrySpec{name: tt.entry, data: []byte("x")})

			_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
			if !errors.Is(err, ErrInvalidPath) {
				t.Fatalf("Open() error = %v, want ErrInvalidPath", err)
			}
		})
	}
}

func TestOpenAcceptsConsistentImplicitDirectories(t *testing.T) {
	t.Parallel()

	data := buildZip(t,
		zipEntrySpec{name: "Assets/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "Assets/icons/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "Assets/icon.png", data: []byte("x")},
		zipEntrySpec{name: "Assets/icons/a.png", data: []byte("y")},
	)
	archive := openArchive(t, data, testLimits(len(data)))

	for name, want := range map[string]uint64{
		"Assets/icon.png":    1,
		"Assets/icons/a.png": 1,
	} {
		if got, ok := archive.FileSize(name); !ok || got != want {
			t.Errorf("FileSize(%q) = (%d, %v), want (%d, true)", name, got, ok, want)
		}
	}
}

func TestOpenArchiveWithComment(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	if err := writer.SetComment("nspark archive comment"); err != nil {
		t.Fatalf("SetComment() error = %v", err)
	}
	file, err := writer.CreateHeader(&zip.FileHeader{Name: "a.txt"})
	if err != nil {
		t.Fatalf("CreateHeader() error = %v", err)
	}
	if _, err := file.Write([]byte("a")); err != nil {
		t.Fatalf("write error = %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	data := buf.Bytes()
	archive := openArchive(t, data, testLimits(len(data)))
	if got, ok := archive.FileSize("a.txt"); !ok || got != 1 {
		t.Fatalf("FileSize(a.txt) = (%d, %v), want (1, true)", got, ok)
	}
}

func TestOpenRejectsImplicitDirectoryCaseAmbiguity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		entries []zipEntrySpec
	}{
		{
			name: "explicit directory and implicit parent differ in case",
			entries: []zipEntrySpec{
				{name: "Assets/", mode: fs.ModeDir | 0o755},
				{name: "assets/icon.png", data: []byte("x")},
			},
		},
		{
			name: "two implicit parents differ in case",
			entries: []zipEntrySpec{
				{name: "Foo/a.txt", data: []byte("a")},
				{name: "foo/b.txt", data: []byte("b")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			data := buildZip(t, tt.entries...)

			_, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
			if !errors.Is(err, ErrDuplicatePath) {
				t.Fatalf("Open() error = %v, want ErrDuplicatePath", err)
			}

			var entryErr *EntryError
			if !errors.As(err, &entryErr) || entryErr.Code != CodeCaseCollision {
				t.Fatalf("Open() error = %v, want code %s", err, CodeCaseCollision)
			}
		})
	}
}

func TestOpenContextCanceled(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Open(ctx, bytes.NewReader(data), int64(len(data)), testLimits(len(data)))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Open() error = %v, want context.Canceled", err)
	}
}

func TestOpenEmptyArchive(t *testing.T) {
	t.Parallel()

	data := buildZip(t)
	archive := openArchive(t, data, testLimits(len(data)))

	if _, ok := archive.FileSize("anything"); ok {
		t.Fatal("FileSize() = true for empty archive")
	}

	dir := extractToTemp(t, archive)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("empty archive extracted %d entries", len(entries))
	}
}

func TestFileSize(t *testing.T) {
	t.Parallel()

	data := buildZip(t,
		zipEntrySpec{name: "manifest.json", data: []byte("{}")},
		zipEntrySpec{name: "empty.txt"},
		zipEntrySpec{name: "assets/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "assets/icon.png", data: []byte("PNG")},
	)
	archive := openArchive(t, data, testLimits(len(data)))

	tests := []struct {
		name string
		want uint64
		ok   bool
	}{
		{name: "manifest.json", want: 2, ok: true},
		{name: "empty.txt", want: 0, ok: true},
		{name: "assets", ok: false},
		{name: "assets/", ok: false},
		{name: "assets/icon.png", want: 3, ok: true},
		{name: "ASSETS/ICON.PNG", ok: false},
		{name: "missing.txt", ok: false},
		{name: "", ok: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := archive.FileSize(tt.name)
			if ok != tt.ok || got != tt.want {
				t.Fatalf("FileSize(%q) = (%d, %v), want (%d, %v)", tt.name, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// shortReaderAt 模拟返回静默短读的 ReaderAt，验证有界读取不会吞掉部分读取。
type shortReaderAt struct {
	data []byte
}

func (r shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}

	n := copy(p, r.data[off:])
	if n > 0 {
		n--
	}

	return n, nil
}

// eofShortReaderAt 模拟返回短读并附带 io.EOF 的 ReaderAt，标准库的部分读取
// 路径会忽略这种 io.EOF。
type eofShortReaderAt struct {
	data []byte
}

func (r eofShortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(r.data)) {
		return 0, io.EOF
	}

	n := copy(p, r.data[off:])
	if n > 0 {
		n--
	}

	return n, io.EOF
}

func TestBoundedReaderAtRejectsShortRead(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		src  io.ReaderAt
	}{
		{name: "short read with nil error", src: shortReaderAt{data: []byte("0123456789")}},
		{name: "short read with EOF", src: eofShortReaderAt{data: []byte("0123456789")}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			bounded := &boundedReaderAt{
				src:       tt.src,
				size:      10,
				ctx:       context.Background(),
				limit:     100,
				remaining: 100,
				budgeted:  true,
			}

			var buf [4]byte
			if _, err := bounded.ReadAt(buf[:], 0); !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("ReadAt() error = %v, want io.ErrUnexpectedEOF", err)
			}
		})
	}
}
