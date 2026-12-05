package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
)

// Limits 是调用方必须显式提供的归档与解包资源上限。
//
// 所有字段都必须为正数，本包不提供任何默认值。字段语义：
//   - ArchiveBytes：ZIP 源文件允许的物理字节数。
//   - DirectoryReadBytes：Open 读取中央目录及相关结构时允许读取的字节数。
//   - Entries：中央目录允许的条目总数。
//   - PathBytes：单个规范化路径允许的最大字节数。
//   - Depth：单个路径允许的最大层级数（顶层文件为 1）。
//   - FileBytes：单个文件解压后允许的最大字节数。
//   - TotalBytes：全部文件解压后允许的最大总字节数。
//   - CompressionRatio：单个文件允许的最大解压/压缩字节比。
type Limits struct {
	ArchiveBytes       int64
	DirectoryReadBytes int64
	Entries            int
	PathBytes          int
	Depth              int
	FileBytes          int64
	TotalBytes         int64
	CompressionRatio   uint64
}

var (
	// ErrInvalidLimits 表示调用方提供的 Limits 存在非正数项。
	ErrInvalidLimits = errors.New("archive: invalid limits")
	// ErrInvalidArchive 表示源、大小或目标根等输入不合法。
	ErrInvalidArchive = errors.New("archive: invalid archive input")
	// ErrLimitExceeded 表示归档超过了调用方提供的某一项资源上限。
	ErrLimitExceeded = errors.New("archive: limit exceeded")
	// ErrCorruptArchive 表示 ZIP 结构、CRC 或条目数据损坏。
	ErrCorruptArchive = errors.New("archive: corrupt archive")
	// ErrUnsupportedArchive 表示条目使用了不支持的压缩方法或加密。
	ErrUnsupportedArchive = errors.New("archive: unsupported archive")
	// ErrEntryExists 表示解包目标位置已存在同名文件，拒绝覆盖。
	ErrEntryExists = errors.New("archive: destination already exists")
)

// LimitError 描述某一项资源上限被超过。
type LimitError struct {
	Limit string // 被超过的限制名
	Value uint64 // 实际值
	Max   uint64 // 调用方提供的上限
}

// Error 实现 error 接口。
func (e *LimitError) Error() string {
	return fmt.Sprintf("archive: %s limit exceeded: value %d, max %d", e.Limit, e.Value, e.Max)
}

// Unwrap 将限制错误映射到 ErrLimitExceeded。
func (e *LimitError) Unwrap() error { return ErrLimitExceeded }

// Archive 是已完成结构预检、可解包的 ZIP 归档。
//
// Archive 依赖调用方提供的 io.ReaderAt 在整个使用期间保持打开且内容不变；
// 它不复制源数据，也不承诺检测同一用户下其他程序对源文件的并发修改。
// Archive 不是并发安全的：Open 之后应串行调用 Extract。
type Archive struct {
	src     *boundedReaderAt
	entries []archiveEntry
	sizes   map[string]uint64
	kinds   map[string]EntryKind
	limits  Limits
}

// EntryKind 是归档成员的类型。
type EntryKind uint8

const (
	// EntryFile 表示普通文件成员。
	EntryFile EntryKind = iota + 1
	// EntryDirectory 表示目录成员。
	EntryDirectory
)

// archiveEntry 是预检后的单个归档条目。
type archiveEntry struct {
	file *zip.File
	path string // 规范化后的相对路径
	dir  bool
}

// Open 读取并预检 ZIP 归档。
//
// src 与 size 必须对应同一份完整 ZIP 数据，且 src 需在返回的 Archive 使用
// 期间保持打开。Open 预检中央目录和文件头，不解压、不写入、不执行包内内容。
// 所有 Limits 字段必须为正；源不是以 ZIP 结构开头、资源超限、ZIP 损坏、
// 条目加密或使用 Store/Deflate 之外的压缩方法都会返回错误。
//
// Open 不保证源数据在调用后被其他程序修改时的 TOCTOU 安全；调用方应使用
// 自己信任、保持打开的源。
func Open(ctx context.Context, src io.ReaderAt, size int64, limits Limits) (*Archive, error) {
	if err := validateLimits(limits); err != nil {
		return nil, err
	}
	if src == nil {
		return nil, fmt.Errorf("%w: nil source", ErrInvalidArchive)
	}
	if size <= 0 {
		return nil, fmt.Errorf("%w: size must be positive", ErrInvalidArchive)
	}
	if size > limits.ArchiveBytes {
		return nil, &LimitError{Limit: "archive_bytes", Value: uint64(size), Max: uint64(limits.ArchiveBytes)}
	}
	if ctx == nil {
		ctx = context.Background()
	}

	bounded := &boundedReaderAt{
		src:       src,
		size:      size,
		ctx:       ctx,
		limit:     limits.DirectoryReadBytes,
		remaining: limits.DirectoryReadBytes,
		budgeted:  true,
	}

	// 入口必须是 ZIP 本体，而不是任意前缀拼接的 ZIP。
	if err := checkArchiveStart(bounded, size); err != nil {
		return nil, classifyOpenError(err)
	}

	if err := preflightEntryCount(ctx, bounded, size, limits); err != nil {
		return nil, classifyOpenError(err)
	}

	reader, err := zip.NewReader(bounded, size)
	if err != nil {
		return nil, classifyOpenError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(reader.File) > limits.Entries {
		return nil, &LimitError{Limit: "entries", Value: uint64(len(reader.File)), Max: uint64(limits.Entries)}
	}

	// 到这里中央目录已经读取完成；路径冲突索引及条目数据范围检查不再消耗
	// 中央目录预算，但仍受归档物理大小和上下文限制。
	bounded.disableBudget()
	if err := validateEntries(ctx, reader.File, limits.PathBytes, limits.Depth); err != nil {
		return nil, err
	}
	entries, sizes, kinds, err := inspectEntries(ctx, reader.File, size, limits)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 中央目录预算只约束 Open；解包阶段改由 Extract 的上下文和限额约束。
	bounded.disableBudget()

	return &Archive{
		src:     bounded,
		entries: entries,
		sizes:   sizes,
		kinds:   kinds,
		limits:  limits,
	}, nil
}

const (
	zipEndOfCentralDirLen  = 22
	zipCentralDirHeaderLen = 46
	zip64LocatorLen        = 20
	zip64EndMinLen         = 56
	zip64EndRecordSize     = 44
	zipEndSearchBytes      = 65*1024 + zipEndOfCentralDirLen
)

type zipDirectoryInfo struct {
	entries         uint64
	directorySize   uint64
	directoryOffset uint64
	directoryEnd    uint64
}

// preflightEntryCount 在调用 zip.NewReader 前检查中央目录记录数和遍历范围。
//
// 标准库解析器会先按 EOCD 的记录数预分配 File 切片；这里先读取有限的尾部
// 结构并检查声明的记录数，避免超过调用方条目上限的包先触发不受控预分配。
// 对 ZIP64 使用其扩展记录中的 64 位条目数；结构不完整时让标准库返回更具体
// 的损坏错误。
func preflightEntryCount(ctx context.Context, r *boundedReaderAt, size int64, limits Limits) error {
	if size < zipEndOfCentralDirLen {
		return fmt.Errorf("%w: file too short for end of central directory", ErrCorruptArchive)
	}

	readLen := int64(1024)
	if readLen > size {
		readLen = size
	}
	start := size - readLen
	buf := make([]byte, readLen)
	if _, err := r.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	candidates := findEndOfCentralDirectories(buf)
	if !hasEOCDAtArchiveEnd(candidates, buf, start, size) {
		readLen = int64(zipEndSearchBytes)
		if readLen > size {
			readLen = size
		}
		start = size - readLen
		buf = make([]byte, readLen)
		if _, err := r.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		candidates = findEndOfCentralDirectories(buf)
	}
	var lastErr error
	for _, endIndex := range candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		commentLen := uint64(binary.LittleEndian.Uint16(buf[endIndex+20 : endIndex+22]))
		endOffset := start + int64(endIndex)
		if uint64(endOffset)+uint64(zipEndOfCentralDirLen)+commentLen != uint64(size) {
			lastErr = fmt.Errorf("%w: end of central directory is not at archive end", ErrCorruptArchive)
			continue
		}
		info := zipDirectoryInfo{
			entries:         uint64(binary.LittleEndian.Uint16(buf[endIndex+10:])),
			directorySize:   uint64(binary.LittleEndian.Uint32(buf[endIndex+12:])),
			directoryOffset: uint64(binary.LittleEndian.Uint32(buf[endIndex+16:])),
			directoryEnd:    uint64(endOffset),
		}

		if info.entries == 0xffff || info.directorySize == 0xffffffff || info.directoryOffset == 0xffffffff {
			zip64, err := readZip64Directory(ctx, r, endOffset, size)
			if err != nil {
				lastErr = err
				continue
			}
			info = zip64
		}
		if info.directoryOffset > info.directoryEnd ||
			info.directorySize > info.directoryEnd-info.directoryOffset {
			lastErr = fmt.Errorf("%w: central directory range exceeds end record", ErrCorruptArchive)
			continue
		}
		if info.directorySize != info.directoryEnd-info.directoryOffset {
			lastErr = fmt.Errorf("%w: central directory does not end at end record", ErrCorruptArchive)
			continue
		}
		if info.directoryEnd > uint64(size) {
			lastErr = fmt.Errorf("%w: central directory end exceeds archive", ErrCorruptArchive)
			continue
		}
		if info.entries > uint64(limits.Entries) {
			return &LimitError{Limit: "entries", Value: info.entries, Max: uint64(limits.Entries)}
		}
		if info.entries > 0 && info.directorySize/info.entries < zipCentralDirHeaderLen {
			lastErr = fmt.Errorf("%w: central directory is too small for %d entries", ErrCorruptArchive, info.entries)
			continue
		}

		return nil
	}
	if lastErr != nil {
		return lastErr
	}

	return fmt.Errorf("%w: invalid end of central directory", ErrCorruptArchive)
}

// readZip64Directory 读取 EOCD 前的 ZIP64 locator 和 ZIP64 EOCD 目录信息。
func readZip64Directory(ctx context.Context, r *boundedReaderAt, endOffset, size int64) (zipDirectoryInfo, error) {
	var zero zipDirectoryInfo
	locatorOffset := endOffset - zip64LocatorLen
	if locatorOffset < 0 {
		return zero, fmt.Errorf("%w: missing ZIP64 locator", ErrCorruptArchive)
	}
	var locator [zip64LocatorLen]byte
	if _, err := r.ReadAt(locator[:], locatorOffset); err != nil && !errors.Is(err, io.EOF) {
		return zero, err
	}
	if binary.LittleEndian.Uint32(locator[:4]) != 0x07064b50 ||
		binary.LittleEndian.Uint32(locator[4:8]) != 0 ||
		binary.LittleEndian.Uint32(locator[16:20]) != 1 {
		return zero, fmt.Errorf("%w: invalid ZIP64 locator", ErrCorruptArchive)
	}
	zip64Offset := binary.LittleEndian.Uint64(locator[8:16])
	if zip64Offset > uint64(size) || zip64Offset > uint64(math.MaxInt64) {
		return zero, fmt.Errorf("%w: invalid ZIP64 end offset", ErrCorruptArchive)
	}
	if uint64(size)-zip64Offset < zip64EndMinLen {
		return zero, fmt.Errorf("%w: truncated ZIP64 end of central directory", ErrCorruptArchive)
	}
	var header [zip64EndMinLen]byte
	if _, err := r.ReadAt(header[:], int64(zip64Offset)); err != nil && !errors.Is(err, io.EOF) {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	recordSize := binary.LittleEndian.Uint64(header[4:12])
	available := uint64(size) - zip64Offset
	locatorEnd := uint64(locatorOffset)
	if binary.LittleEndian.Uint32(header[:4]) != 0x06064b50 || recordSize < zip64EndRecordSize ||
		recordSize > available-12 || locatorEnd < zip64Offset+12 ||
		recordSize != locatorEnd-zip64Offset-12 {
		return zero, fmt.Errorf("%w: invalid ZIP64 end of central directory", ErrCorruptArchive)
	}

	return zipDirectoryInfo{
		entries:         binary.LittleEndian.Uint64(header[32:40]),
		directorySize:   binary.LittleEndian.Uint64(header[40:48]),
		directoryOffset: binary.LittleEndian.Uint64(header[48:56]),
		directoryEnd:    zip64Offset,
	}, nil
}

// hasEOCDAtArchiveEnd 判断候选记录是否完整覆盖到归档末尾。
func hasEOCDAtArchiveEnd(candidates []int, data []byte, start, size int64) bool {
	for _, index := range candidates {
		commentLen := uint64(binary.LittleEndian.Uint16(data[index+20 : index+22]))
		end := uint64(start) + uint64(index) + uint64(zipEndOfCentralDirLen) + commentLen
		if end == uint64(size) {
			return true
		}
	}

	return false
}

// findEndOfCentralDirectories 返回尾部缓冲区内所有完整 EOCD 记录的位置，按从后到前排序。
func findEndOfCentralDirectories(data []byte) []int {
	signature := []byte{'P', 'K', 0x05, 0x06}
	var indexes []int
	for i := len(data) - zipEndOfCentralDirLen; i >= 0; i-- {
		if !bytes.Equal(data[i:i+len(signature)], signature) {
			continue
		}
		commentLen := int(binary.LittleEndian.Uint16(data[i+20 : i+22]))
		if i+zipEndOfCentralDirLen+commentLen <= len(data) {
			indexes = append(indexes, i)
		}
	}

	return indexes
}

// FileSize 返回归档内精确相对文件名的解压后字节数。
//
// name 必须与规范化后的相对路径完全一致（使用 "/" 分隔，无前导 "/"）。
// 目录条目、未知名称或大小写不一致的名称返回 false。空文件返回 (0, true)。
func (a *Archive) FileSize(name string) (uint64, bool) {
	if a == nil {
		return 0, false
	}
	size, ok := a.sizes[name]

	return size, ok
}

// EntryKind 返回归档内精确相对文件名的成员类型。
//
// 未知名称、大小写不一致的名称和被拒绝的特殊文件返回 false。该方法只
// 暴露 Open 阶段已经完成的逻辑索引，不访问源文件或暂存目录。
func (a *Archive) EntryKind(name string) (EntryKind, bool) {
	if a == nil {
		return 0, false
	}
	kind, ok := a.kinds[name]

	return kind, ok
}

// validateLimits 检查调用方提供的所有限额均为正数。
func validateLimits(limits Limits) error {
	checks := []struct {
		name string
		ok   bool
	}{
		{"ArchiveBytes", limits.ArchiveBytes > 0},
		{"DirectoryReadBytes", limits.DirectoryReadBytes > 0},
		{"Entries", limits.Entries > 0},
		{"PathBytes", limits.PathBytes > 0},
		{"Depth", limits.Depth > 0},
		{"FileBytes", limits.FileBytes > 0},
		{"TotalBytes", limits.TotalBytes > 0},
		{"CompressionRatio", limits.CompressionRatio > 0},
	}
	for _, check := range checks {
		if !check.ok {
			return fmt.Errorf("%w: %s must be positive", ErrInvalidLimits, check.name)
		}
	}

	return nil
}

var (
	localFileHeaderSignature      = []byte{'P', 'K', 0x03, 0x04}
	endOfCentralDirSignature      = []byte{'P', 'K', 0x05, 0x06}
	zip64EndOfCentralDirSignature = []byte{'P', 'K', 0x06, 0x06}
)

// checkArchiveStart 确认文件从 ZIP 本地文件头、中央目录结束记录或 ZIP64 结束
// 记录开始，从而拒绝自解压程序等任意前缀加 ZIP 的容器。
func checkArchiveStart(r io.ReaderAt, size int64) error {
	if size < int64(len(localFileHeaderSignature)) {
		return fmt.Errorf("%w: file too short for ZIP signature", ErrCorruptArchive)
	}

	var signature [4]byte
	n, err := r.ReadAt(signature[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if n != len(signature) {
		return fmt.Errorf("%w: %w", ErrCorruptArchive, io.ErrUnexpectedEOF)
	}
	if bytes.Equal(signature[:], localFileHeaderSignature) ||
		bytes.Equal(signature[:], endOfCentralDirSignature) ||
		bytes.Equal(signature[:], zip64EndOfCentralDirSignature) {
		return nil
	}

	return fmt.Errorf("%w: missing ZIP signature at offset 0", ErrCorruptArchive)
}

// inspectEntries 在路径预检之后应用条目限额、压缩方法与大小约束，并建立索引。
func inspectEntries(ctx context.Context, files []*zip.File, size int64, limits Limits) ([]archiveEntry, map[string]uint64, map[string]EntryKind, error) {
	entries := make([]archiveEntry, 0, len(files))
	sizes := make(map[string]uint64, len(files))
	kinds := make(map[string]EntryKind, len(files))
	var total uint64

	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, nil, nil, err
		}
		if file == nil {
			continue
		}

		logical, err := NormalizePath(file.Name)
		if err != nil {
			return nil, nil, nil, err
		}
		if len(logical) > limits.PathBytes {
			return nil, nil, nil, &LimitError{Limit: "path_bytes", Value: uint64(len(logical)), Max: uint64(limits.PathBytes)}
		}
		if depth := pathDepth(logical); depth > limits.Depth {
			return nil, nil, nil, &LimitError{Limit: "depth", Value: uint64(depth), Max: uint64(limits.Depth)}
		}

		// 通用 ZIP 加密标志位；本包不接受任何加密条目。
		if file.Flags&0x1 != 0 {
			return nil, nil, nil, fmt.Errorf("%w: entry %q is encrypted", ErrUnsupportedArchive, file.Name)
		}
		if file.Method != zip.Store && file.Method != zip.Deflate {
			return nil, nil, nil, fmt.Errorf("%w: entry %q uses compression method %d", ErrUnsupportedArchive, file.Name, file.Method)
		}
		if file.CompressedSize64 > uint64(size) {
			return nil, nil, nil, fmt.Errorf("%w: entry %q compressed size %d exceeds archive size", ErrCorruptArchive, file.Name, file.CompressedSize64)
		}

		if err := validateEntryDataRange(file, size); err != nil {
			return nil, nil, nil, err
		}

		if file.Mode().IsDir() {
			// 目录条目不应携带解压数据；压缩大小非零但解压大小为零的
			// 历史工具产物允许通过，解包时也不会读取目录数据。
			if file.UncompressedSize64 != 0 {
				return nil, nil, nil, fmt.Errorf("%w: directory %q declares %d uncompressed bytes", ErrCorruptArchive, file.Name, file.UncompressedSize64)
			}
			entries = append(entries, archiveEntry{file: file, path: logical, dir: true})
			kinds[logical] = EntryDirectory

			continue
		}

		if file.UncompressedSize64 > uint64(limits.FileBytes) {
			return nil, nil, nil, &LimitError{Limit: "file_bytes", Value: file.UncompressedSize64, Max: uint64(limits.FileBytes)}
		}
		if exceedsCompressionRatio(file.UncompressedSize64, file.CompressedSize64, limits.CompressionRatio) {
			return nil, nil, nil, fmt.Errorf("%w: entry %q compression ratio %d/%d exceeds %d", ErrLimitExceeded, file.Name, file.UncompressedSize64, file.CompressedSize64, limits.CompressionRatio)
		}

		var ok bool
		total, ok = addWithinLimit(total, file.UncompressedSize64, uint64(limits.TotalBytes))
		if !ok {
			return nil, nil, nil, &LimitError{Limit: "total_bytes", Value: saturatingAdd(total, file.UncompressedSize64), Max: uint64(limits.TotalBytes)}
		}

		sizes[logical] = file.UncompressedSize64
		kinds[logical] = EntryFile
		entries = append(entries, archiveEntry{file: file, path: logical})
	}

	return entries, sizes, kinds, nil
}

// validateEntryDataRange 确认条目的本地头与压缩数据完整落在归档范围内。
//
// archive/zip 会延迟读取本地文件头；这里在 Open 阶段显式解析数据偏移，避免
// 把中央目录中伪造的偏移或压缩大小推迟到暂存目录写入阶段才暴露。
func validateEntryDataRange(file *zip.File, size int64) error {
	if file == nil {
		return fmt.Errorf("%w: nil ZIP entry", ErrInvalidArchive)
	}

	offset, err := file.DataOffset()
	if err != nil {
		return fmt.Errorf("%w: entry %q local header: %w", ErrCorruptArchive, file.Name, err)
	}
	if offset < 0 || offset > size {
		return fmt.Errorf("%w: entry %q data offset %d outside archive size %d", ErrCorruptArchive, file.Name, offset, size)
	}
	available := uint64(size - offset)
	if file.CompressedSize64 > available {
		return fmt.Errorf("%w: entry %q data range exceeds archive: offset %d, size %d, archive %d", ErrCorruptArchive, file.Name, offset, file.CompressedSize64, size)
	}

	return nil
}

// pathDepth 返回规范化路径的层级数，顶层文件为 1。
func pathDepth(path string) int {
	if path == "" {
		return 0
	}

	return strings.Count(path, "/") + 1
}

// exceedsCompressionRatio 判断解压字节数是否超过压缩字节数乘以限额。
// 乘法可能溢出时真实乘积大于 uint64 上限，此时比值不会超限。
func exceedsCompressionRatio(uncompressed, compressed, ratio uint64) bool {
	if uncompressed == 0 {
		return false
	}
	if ratio == 0 || compressed == 0 {
		return true
	}
	if compressed > math.MaxUint64/ratio {
		return false
	}

	return uncompressed > compressed*ratio
}

// addWithinLimit 在不超过 limit 的前提下返回 total+add。
func addWithinLimit(total, add, limit uint64) (uint64, bool) {
	if add > limit || total > limit-add {
		return total, false
	}

	return total + add, true
}

// saturatingAdd 返回 a+b，溢出时返回 uint64 上限，便于报告尝试值。
func saturatingAdd(a, b uint64) uint64 {
	if b > math.MaxUint64-a {
		return math.MaxUint64
	}

	return a + b
}

// classifyOpenError 将 Open 阶段错误归入取消、限制、损坏等稳定类别。
func classifyOpenError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrLimitExceeded) || errors.Is(err, ErrInvalidLimits) ||
		errors.Is(err, ErrInvalidArchive) || errors.Is(err, ErrCorruptArchive) {
		return err
	}
	// 标准库在 GODEBUG=zipinsecurepath=0 时会因非本地名称返回该错误；
	// 这属于路径预检问题，而不是 ZIP 结构损坏。
	if errors.Is(err, zip.ErrInsecurePath) {
		return fmt.Errorf("%w: %w", ErrInvalidPath, err)
	}

	return fmt.Errorf("%w: %w", ErrCorruptArchive, err)
}

// boundedReaderAt 为 zip.NewReader 提供有界读取：限制 Open 阶段的中央目录
// 读取预算、检查上下文取消，并拒绝底层返回的静默短读。
type boundedReaderAt struct {
	src  io.ReaderAt
	size int64

	mu        sync.Mutex
	ctx       context.Context
	limit     int64
	remaining int64
	budgeted  bool
}

// setContext 替换解包阶段使用的上下文。
func (b *boundedReaderAt) setContext(ctx context.Context) {
	if ctx == nil {
		ctx = context.Background()
	}
	b.mu.Lock()
	b.ctx = ctx
	b.mu.Unlock()
}

// disableBudget 关闭中央目录读取预算，供解包阶段复用同一 ReaderAt。
func (b *boundedReaderAt) disableBudget() {
	b.mu.Lock()
	b.budgeted = false
	b.mu.Unlock()
}

// ReadAt 实现 io.ReaderAt。
func (b *boundedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off < 0 {
		return 0, fmt.Errorf("%w: negative read offset", ErrInvalidArchive)
	}
	if off >= b.size {
		return 0, io.EOF
	}

	clipped := false
	if int64(len(p)) > b.size-off {
		p = p[:b.size-off]
		clipped = true
	}

	b.mu.Lock()
	ctx := b.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if b.budgeted {
		if int64(len(p)) > b.remaining {
			value := uint64(b.limit-b.remaining) + uint64(len(p))
			b.mu.Unlock()

			return 0, &LimitError{Limit: "directory_read_bytes", Value: value, Max: uint64(b.limit)}
		}
		b.remaining -= int64(len(p))
	}
	b.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	n, err := b.src.ReadAt(p, off)
	if n < 0 || n > len(p) {
		return 0, fmt.Errorf("%w: invalid read count %d", ErrInvalidArchive, n)
	}
	// 标准库部分读取路径会把短读和 io.EOF 当作正常结束；这里把未读满的
	// 请求强制暴露为错误，避免用零填充的缓冲区继续解析。
	if n != len(p) {
		if err == nil || errors.Is(err, io.EOF) {
			return n, io.ErrUnexpectedEOF
		}

		return n, err
	}
	if err == nil && clipped {
		err = io.EOF
	}

	return n, err
}
