//go:build windows

package windows

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/search"
)

const (
	// iconEdge 是生成的 PNG 边长。64 px 在 200% 缩放下对应 32 pt 的界面图标。
	iconEdge = 64
	// iconPathBuffer 覆盖长路径以及环境变量展开后的结果。
	iconPathBuffer = 32768
	// slgpRawPath 让 IShellLinkW.GetPath 返回快捷方式中保存的原始路径，
	// 而不是解析环境变量或搜索后的路径。
	slgpRawPath = 0x00000004
	// stgmRead 是 IPersistFile.Load 使用的只读访问模式。
	stgmRead = 0x00000000
	// coinitFlags 要求 STA。Shell 链接对象按 STA 使用最稳妥。
	coinitFlags = win.COINIT_APARTMENTTHREADED | win.COINIT_DISABLE_OLE1DDE
)

// Shell 链接与持久化接口的 CLSID/IID。
var (
	clsidShellLink = win.GUID{
		Data1: 0x00021401, Data2: 0, Data3: 0,
		Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidShellLinkW = win.GUID{
		Data1: 0x000214f9, Data2: 0, Data3: 0,
		Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidPersistFile = win.GUID{
		Data1: 0x0000010b, Data2: 0, Data3: 0,
		Data4: [8]byte{0xc0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
)

// COM 与图标相关的系统函数。这里只加载公开的系统 DLL。
var (
	procCoInitializeEx   = win.NewLazySystemDLL("ole32.dll").NewProc("CoInitializeEx")
	procCoUninitialize   = win.NewLazySystemDLL("ole32.dll").NewProc("CoUninitialize")
	procCoCreateInstance = win.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")

	procSHDefExtractIconW = win.NewLazySystemDLL("shell32.dll").NewProc("SHDefExtractIconW")

	procDestroyIcon = win.NewLazySystemDLL("user32.dll").NewProc("DestroyIcon")
	procGetDC       = win.NewLazySystemDLL("user32.dll").NewProc("GetDC")
	procReleaseDC   = win.NewLazySystemDLL("user32.dll").NewProc("ReleaseDC")
	procGetIconInfo = win.NewLazySystemDLL("user32.dll").NewProc("GetIconInfo")

	procCreateCompatibleDC = win.NewLazySystemDLL("gdi32.dll").NewProc("CreateCompatibleDC")
	procDeleteDC           = win.NewLazySystemDLL("gdi32.dll").NewProc("DeleteDC")
	procDeleteObject       = win.NewLazySystemDLL("gdi32.dll").NewProc("DeleteObject")
	procGetObjectW         = win.NewLazySystemDLL("gdi32.dll").NewProc("GetObjectW")
	procGetDIBits          = win.NewLazySystemDLL("gdi32.dll").NewProc("GetDIBits")
)

// COM 接口方法的虚表下标；IUnknown 固定占用前三项。
const (
	comQueryInterface = 0
	comRelease        = 2

	shellLinkGetPath         = 3
	shellLinkGetIconLocation = 16
	persistFileLoad          = 5
)

const comVtableSize = 32

// comObject 是 COM 接口指针指向的对象：首字段为虚表指针。
type comObject struct {
	vtbl *[comVtableSize]uintptr
}

// callProc 调用 Win32 函数，并保证作为 uintptr 传入的 Go 指针存活到调用结束。
//
//go:uintptrescapes
func callProc(address uintptr, args ...uintptr) uintptr {
	result, _, _ := syscall.SyscallN(address, args...)
	return result
}

// call 调用 COM 接口方法；方法与 IUnknown 一样以接口指针作为第一个参数。
//
//go:uintptrescapes
func (o *comObject) call(method int, args ...uintptr) uintptr {
	var prefix [1]uintptr
	all := append(prefix[:0], uintptr(unsafe.Pointer(o)))
	all = append(all, args...)
	result, _, _ := syscall.SyscallN(o.vtbl[method], all...)
	// 接收者不是 uintptr 参数，单独保活，避免虚表指针在调用中被回收。
	runtime.KeepAlive(o)
	return result
}

// failedHR 报告 HRESULT 是否表示失败。S_OK 与 S_FALSE 都按成功处理。
func failedHR(hr uintptr) bool {
	return int32(uint32(hr)) < 0
}

// comScope 把当前 goroutine 锁定到 OS 线程并初始化 STA。
type comScope struct {
	locked bool
	uninit bool
}

// newCOMScope 在当前 goroutine 上初始化 COM；失败时返回 nil。
//
// 返回 RPC_E_CHANGED_MODE 表示该线程已被其他代码以不同套间模型初始化。此时
// 仍尝试使用 Shell 链接对象，但不能配对调用 CoUninitialize。
func newCOMScope() *comScope {
	runtime.LockOSThread()
	hr := callProc(procCoInitializeEx.Addr(), 0, uintptr(coinitFlags))
	if failedHR(hr) {
		if uint32(hr) != uint32(win.RPC_E_CHANGED_MODE) {
			runtime.UnlockOSThread()
			return nil
		}
		return &comScope{locked: true}
	}
	return &comScope{locked: true, uninit: true}
}

func (s *comScope) close() {
	if s == nil {
		return
	}
	if s.uninit {
		callProc(procCoUninitialize.Addr())
	}
	if s.locked {
		runtime.UnlockOSThread()
	}
}

// newCOMObject 通过 CoCreateInstance 创建进程内 COM 对象。
func newCOMObject(clsid, iid *win.GUID) *comObject {
	var object *comObject
	hr := callProc(
		procCoCreateInstance.Addr(),
		uintptr(unsafe.Pointer(clsid)),
		0,
		uintptr(win.CLSCTX_INPROC_SERVER),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&object)),
	)
	if failedHR(hr) || object == nil {
		return nil
	}
	return object
}

// query 通过 QueryInterface 获取同一对象的另一个接口。
func (o *comObject) query(iid *win.GUID) *comObject {
	if o == nil {
		return nil
	}
	var object *comObject
	hr := o.call(comQueryInterface, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(&object)))
	if failedHR(hr) || object == nil {
		return nil
	}
	return object
}

func (o *comObject) release() {
	if o != nil {
		o.call(comRelease)
	}
}

// newShellLink 创建 IShellLinkW 并取出对应的 IPersistFile。
func newShellLink() (link, persist *comObject) {
	link = newCOMObject(&clsidShellLink, &iidShellLinkW)
	if link == nil {
		return nil, nil
	}
	persist = link.query(&iidPersistFile)
	if persist == nil {
		link.release()
		return nil, nil
	}
	return link, persist
}

// iconSource 描述一个可供提取图标的本地来源。
type iconSource struct {
	path  string
	index int
}

// iconSourceKey 用于在进程内缓存图标来源；Windows 路径大小写不敏感。
type iconSourceKey struct {
	path  string
	index int
}

func (s iconSource) key() iconSourceKey {
	return iconSourceKey{path: strings.ToLower(filepath.Clean(s.path)), index: s.index}
}

// iconDataURICache 缓存同一进程内成功或失败的图标来源，避免重复解析和提取。
var iconDataURICache = struct {
	sync.Mutex
	entries map[iconSourceKey]string
}{entries: make(map[iconSourceKey]string)}

func cachedIconDataURI(source iconSource) (string, bool) {
	iconDataURICache.Lock()
	defer iconDataURICache.Unlock()
	uri, ok := iconDataURICache.entries[source.key()]
	return uri, ok
}

func rememberIconDataURI(source iconSource, uri string) {
	iconDataURICache.Lock()
	defer iconDataURICache.Unlock()
	iconDataURICache.entries[source.key()] = uri
}

// ApplicationIcons 为 entries 中的常规本机 .lnk 程序条目补充 PNG data URI 图标。
//
// 返回值始终是 entries 的保序浅拷贝；失败、不可信来源或被取消时都只把图标留空，
// 不会删除条目或覆盖已有 IconDataURI。函数同步逐条处理，并在锁定 OS 线程的 STA
// 上使用 COM，适合由发现列表发布后的后台任务调用。
func ApplicationIcons(ctx context.Context, entries []search.Entry) []search.Entry {
	result := slices.Clone(entries)
	if !slices.ContainsFunc(result, needsApplicationIcon) {
		return result
	}
	if ctx.Err() != nil {
		return result
	}

	scope := newCOMScope()
	if scope == nil {
		return result
	}
	defer scope.close()

	converter := newIconConverter()
	if converter == nil {
		return result
	}
	defer converter.close()

	for i := range result {
		// 取消后保留原有条目和已经取得的图标，只停止后续处理。
		if ctx.Err() != nil {
			break
		}

		entry := &result[i]
		if !needsApplicationIcon(*entry) || !isLocalShortcut(entry.Target) {
			continue
		}
		entry.IconDataURI = shortcutIconDataURI(converter, entry.Target)
	}
	return result
}

// needsApplicationIcon 报告条目是否还需要补充图标。
func needsApplicationIcon(entry search.Entry) bool {
	return entry.Kind == search.Application &&
		entry.IconDataURI == "" &&
		strings.EqualFold(filepath.Ext(entry.Target), ".lnk")
}

// isLocalShortcut 确认路径是常规本机 .lnk 文件。
func isLocalShortcut(path string) bool {
	return strings.EqualFold(filepath.Ext(path), ".lnk") && isLocalRegularFile(path)
}

// localRejectedAttributes 是读取图标前必须拒绝的属性：重解析点（符号链接、
// 目录联接）、离线占位和按需回填文件都可能把读取引向其它位置或远程存储。
const localRejectedAttributes = win.FILE_ATTRIBUTE_REPARSE_POINT |
	win.FILE_ATTRIBUTE_OFFLINE |
	win.FILE_ATTRIBUTE_RECALL_ON_OPEN |
	win.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS

// isLocalRegularFile 只接受本机固定或可移动磁盘上的常规文件。
//
// 路径必须是未经 Clean 改写的普通本地写法；检查从卷根逐级走到叶节点，任何
// 一级目录或文件出现重解析点、离线或按需回填属性都拒绝。这样不会经由父目录
// 的联接或占位把图标读取引向其它位置，也不会跟随它们读取图标。
//
// 这是基于路径的防御层，并非操作系统的强制隔离：检查与后续图标读取之间仍存在
// 竞态，无法保证同一路径在读取前没有被替换，也不能完全隔绝 COM/Shell 的行为。
func isLocalRegularFile(path string) bool {
	if !isCanonicalLocalPath(path) {
		return false
	}

	volume := filepath.VolumeName(path)
	// 盘符必须直接映射到磁盘卷，目录型盘符别名没有可供本检查遍历的上游目录。
	device, err := win.UTF16PtrFromString(volume)
	if err != nil {
		return false
	}
	var target [512]uint16
	if _, err := win.QueryDosDevice(device, &target[0], uint32(len(target))); err != nil ||
		!isDirectDiskVolume(win.UTF16ToString(target[:])) {
		return false
	}
	root, err := win.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return false
	}
	switch win.GetDriveType(root) {
	case win.DRIVE_FIXED, win.DRIVE_REMOVABLE:
	default:
		return false
	}

	return hasPlainLocalComponents(path)
}

// isDirectDiskVolume 只接受直接磁盘卷；不认识的设备映射退回通用图标。
func isDirectDiskVolume(target string) bool {
	number, ok := strings.CutPrefix(target, `\Device\HarddiskVolume`)
	if !ok {
		return false
	}
	_, err := strconv.ParseUint(number, 10, 32)
	return err == nil
}

// isCanonicalLocalPath 报告 path 是否是普通本地绝对路径。
//
// 要求带盘符、只使用反斜杠、无 UNC/设备前缀，卷名之外没有冒号（避免 NTFS
// 备用数据流），并且 filepath.Clean 不改变写法（不含 `.`、`..`、重复分隔符、
// 末尾分隔符，或会被 Win32 静默裁剪的段末尾点/空格）。
//
// 调用方必须把这条完全相同的字符串同时用于属性检查和系统 API，避免“检查一个
// 路径、读取另一个路径”。返回 false 的写法一律放弃，不做静默修正。
func isCanonicalLocalPath(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	// UNC（\\server\share、//server/share）和 \\?\、\\.\ 设备路径都拒绝。
	if hasWindowsPathPrefix(path) || strings.ContainsRune(path, '/') {
		return false
	}

	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return false
	}
	rest := path[len(volume):]
	if rest == "" || rest[0] != '\\' {
		return false
	}
	// 本地相对部分不能包含备用数据流或 Windows 保留设备名。
	if !filepath.IsLocal(rest[1:]) {
		return false
	}
	// Win32 会静默裁剪路径段末尾的点和空格，导致检查与 API 看到不同的名字。
	for part := range strings.SplitSeq(strings.TrimPrefix(rest, `\`), `\`) {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	// Clean 保持原样，说明路径已处于唯一的规范写法。
	return filepath.Clean(path) == path
}

// hasPlainLocalComponents 从卷根开始逐级检查到叶节点。
func hasPlainLocalComponents(path string) bool {
	volume := filepath.VolumeName(path)
	root := volume + `\`

	// 先检查卷根：它必须是普通目录，且没有重解析、离线或回填属性。
	rootName, err := win.UTF16PtrFromString(root)
	if err != nil {
		return false
	}
	rootAttrs, err := win.GetFileAttributes(rootName)
	if err != nil || !isAcceptableLocalComponent(rootAttrs, false) {
		return false
	}

	rest := strings.TrimPrefix(path[len(volume):], `\`)
	if rest == "" {
		return false // 卷根本身不是文件。
	}

	parts := strings.Split(rest, `\`)
	current := root
	for i, part := range parts {
		// 已经过 isCanonicalLocalPath，这里保留防御性判断。
		if part == "" || part == "." || part == ".." {
			return false
		}
		current = filepath.Join(current, part)

		name, err := win.UTF16PtrFromString(current)
		if err != nil {
			return false
		}
		attrs, err := win.GetFileAttributes(name)
		if err != nil {
			return false
		}
		if !isAcceptableLocalComponent(attrs, i == len(parts)-1) {
			return false
		}
	}
	return true
}

// isAcceptableLocalComponent 报告某一级路径的属性是否允许继续检查和读取。
// 中间级别必须是目录，叶节点必须是普通文件；任何级别都不允许重解析点、
// 离线或按需回填属性。
func isAcceptableLocalComponent(attrs uint32, leaf bool) bool {
	if attrs&localRejectedAttributes != 0 {
		return false
	}
	if leaf {
		return attrs&win.FILE_ATTRIBUTE_DIRECTORY == 0
	}
	return attrs&win.FILE_ATTRIBUTE_DIRECTORY != 0
}

// hasWindowsPathPrefix 报告路径是否以 UNC 或设备命名空间前缀开头。
func hasWindowsPathPrefix(path string) bool {
	return strings.HasPrefix(path, `\\`) || strings.HasPrefix(path, `//`)
}

// shortcutIconDataURI 读取快捷方式中的原始图标位置，并在失败时退回原始可执行文件。
func shortcutIconDataURI(converter *iconConverter, shortcut string) string {
	iconPath, iconIndex, target, ok := readShortcutIconLocation(shortcut)
	if !ok {
		return ""
	}

	sources := make([]iconSource, 0, 2)
	if path, ok := localIconSource(iconPath); ok {
		sources = append(sources, iconSource{path: path, index: iconIndex})
	}
	if path, ok := localIconSource(target); ok {
		source := iconSource{path: path, index: 0}
		// 图标位置与可执行文件相同时不重复提取。
		if len(sources) == 0 || sources[0].key() != source.key() {
			sources = append(sources, source)
		}
	}

	for _, source := range sources {
		if uri, cached := cachedIconDataURI(source); cached {
			if uri != "" {
				return uri
			}
			continue
		}
		uri := converter.dataURI(source.path, source.index)
		rememberIconDataURI(source, uri)
		if uri != "" {
			return uri
		}
	}
	return ""
}

// readShortcutIconLocation 通过 IShellLinkW/IPersistFile 读取快捷方式的原始
// 图标位置和原始目标路径。这里不调用 Resolve，也不启动目标。
func readShortcutIconLocation(shortcut string) (iconPath string, iconIndex int, target string, ok bool) {
	link, persist := newShellLink()
	if link == nil {
		return "", 0, "", false
	}
	defer link.release()
	defer persist.release()

	file, err := win.UTF16PtrFromString(shortcut)
	if err != nil {
		return "", 0, "", false
	}
	if hr := persist.call(persistFileLoad, uintptr(unsafe.Pointer(file)), stgmRead); failedHR(hr) {
		return "", 0, "", false
	}
	runtime.KeepAlive(file)

	var index int32
	iconBuffer := make([]uint16, iconPathBuffer)
	if hr := link.call(
		shellLinkGetIconLocation,
		uintptr(unsafe.Pointer(&iconBuffer[0])),
		uintptr(len(iconBuffer)),
		uintptr(unsafe.Pointer(&index)),
	); !failedHR(hr) {
		iconPath = win.UTF16ToString(iconBuffer)
	}
	iconIndex = int(index)

	targetBuffer := make([]uint16, iconPathBuffer)
	if hr := link.call(
		shellLinkGetPath,
		uintptr(unsafe.Pointer(&targetBuffer[0])),
		uintptr(len(targetBuffer)),
		0,
		slgpRawPath,
	); !failedHR(hr) {
		target = win.UTF16ToString(targetBuffer)
	}
	return iconPath, iconIndex, target, true
}

// iconResourceExtensions 是系统图标 API 实际能取出图标的常见本地资源类型。
// 其它类型（文本、快捷方式、数据流等）不会作为图标来源交给系统 API。
var iconResourceExtensions = map[string]struct{}{
	".exe": {},
	".dll": {},
	".ico": {},
	".cpl": {},
	".scr": {},
	".ocx": {},
}

// isIconResourceFile 报告路径是否是常见的图标资源类型。
func isIconResourceFile(path string) bool {
	_, ok := iconResourceExtensions[strings.ToLower(filepath.Ext(path))]
	return ok
}

// localIconSource 把快捷方式提供的原始路径转换为可信的本地图标来源。
//
// 返回的是展开环境变量后的规范路径；调用方必须把它原样传给系统 API。只接受
// 能实际取出图标的常见资源类型，并且要求整条路径的每一级都是普通本地对象。
func localIconSource(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	path := expandWindowsEnvironment(raw)
	if path == "" {
		return "", false
	}
	if !isIconResourceFile(path) || !isLocalRegularFile(path) {
		return "", false
	}
	return path, true
}

// expandWindowsEnvironment 展开路径中的 %VAR%，不访问文件系统。
func expandWindowsEnvironment(value string) string {
	if !strings.Contains(value, "%") {
		return value
	}
	source, err := win.UTF16PtrFromString(value)
	if err != nil {
		return ""
	}
	buffer := make([]uint16, iconPathBuffer)
	size, err := win.ExpandEnvironmentStrings(source, &buffer[0], uint32(len(buffer)))
	if err != nil || size == 0 || size > uint32(len(buffer)) {
		return ""
	}
	return win.UTF16ToString(buffer[:size-1])
}

// iconConverter 复用同一个屏幕 DC 和兼容 DC 完成 HICON 到 PNG 的转换。
type iconConverter struct {
	screen win.Handle
	memory win.Handle
}

func newIconConverter() *iconConverter {
	screen := win.Handle(callProc(procGetDC.Addr(), 0))
	if screen == 0 {
		return nil
	}
	memory := win.Handle(callProc(procCreateCompatibleDC.Addr(), uintptr(screen)))
	if memory == 0 {
		callProc(procReleaseDC.Addr(), 0, uintptr(screen))
		return nil
	}
	return &iconConverter{screen: screen, memory: memory}
}

func (c *iconConverter) close() {
	if c == nil {
		return
	}
	if c.memory != 0 {
		callProc(procDeleteDC.Addr(), uintptr(c.memory))
	}
	if c.screen != 0 {
		callProc(procReleaseDC.Addr(), 0, uintptr(c.screen))
	}
}

// dataURI 从本地图标来源提取指定序号的图标并编码为 PNG data URI。
//
// 调用方应传入 localIconSource 返回的路径字符串，以相同路径查询属性和读取图标。
// 这不保证检查与系统读取的是同一个文件对象。
func (c *iconConverter) dataURI(path string, index int) string {
	icon := c.extractIcon(path, index)
	if icon == 0 {
		return ""
	}
	defer callProc(procDestroyIcon.Addr(), uintptr(icon))

	pngBytes, ok := c.iconPNG(icon)
	if !ok {
		return ""
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
}

// extractIcon 使用公开的 SHDefExtractIconW 提取指定尺寸的大图标。
func (c *iconConverter) extractIcon(path string, index int) win.Handle {
	file, err := win.UTF16PtrFromString(path)
	if err != nil {
		return 0
	}

	var large win.Handle
	size := uint32(iconEdge) | uint32(iconEdge)<<16
	hr := callProc(
		procSHDefExtractIconW.Addr(),
		uintptr(unsafe.Pointer(file)),
		uintptr(index),
		0,
		uintptr(unsafe.Pointer(&large)),
		0,
		uintptr(size),
	)
	// 系统调用可能跨越 GC 安全点，显式保活图标路径。
	runtime.KeepAlive(file)
	if failedHR(hr) || large == 0 {
		return 0
	}
	return large
}

// ICONINFO 的布局与 Windows 头文件一致。
type iconInfo struct {
	flags    uint32
	xHotspot uint32
	yHotspot uint32
	mask     win.Handle
	color    win.Handle
}

// BITMAP 的布局与 Windows 头文件一致。
type bitmap struct {
	kind         int32
	width        int32
	height       int32
	widthBytes   int32
	planes       uint16
	bitsPerPixel uint16
	bits         uintptr
}

// BITMAPINFOHEADER + 一个调色板占位；32 位 DIB 不需要实际调色板。
type bitmapInfoHeader struct {
	size          uint32
	width         int32
	height        int32
	planes        uint16
	bitCount      uint16
	compression   uint32
	sizeImage     uint32
	xPelsPerMeter int32
	yPelsPerMeter int32
	clrUsed       uint32
	clrImportant  uint32
}

type bitmapInfo struct {
	header bitmapInfoHeader
	colors [1]uint32
}

const biRGB = 0 // BI_RGB，不压缩。

// iconPNG 把 HICON 转换为 PNG 字节。
func (c *iconConverter) iconPNG(icon win.Handle) ([]byte, bool) {
	var info iconInfo
	if callProc(procGetIconInfo.Addr(), uintptr(icon), uintptr(unsafe.Pointer(&info))) == 0 {
		return nil, false
	}
	// GetIconInfo 返回位图副本，必须在所有路径上释放。
	if info.color != 0 {
		defer callProc(procDeleteObject.Addr(), uintptr(info.color))
	}
	if info.mask != 0 {
		defer callProc(procDeleteObject.Addr(), uintptr(info.mask))
	}

	img, ok := c.iconImage(info)
	if !ok {
		return nil, false
	}
	img = scaleIcon(img, iconEdge)

	var buffer bytes.Buffer
	if err := png.Encode(&buffer, img); err != nil {
		return nil, false
	}
	return buffer.Bytes(), true
}

// iconImage 读取图标位图。彩色图标优先使用自身 alpha；旧式图标没有 alpha 时
// 用掩码恢复透明度，避免透明区域被编码成黑色。
func (c *iconConverter) iconImage(info iconInfo) (*image.NRGBA, bool) {
	if info.color == 0 {
		return c.monochromeIcon(info)
	}

	var color bitmap
	if callProc(
		procGetObjectW.Addr(),
		uintptr(info.color),
		uintptr(unsafe.Sizeof(color)),
		uintptr(unsafe.Pointer(&color)),
	) == 0 {
		return nil, false
	}
	width, height := int(color.width), int(color.height)
	if width <= 0 || height <= 0 || width > 1024 || height > 1024 {
		return nil, false
	}

	colorPixels, ok := c.dibPixels(info.color, width, height)
	if !ok {
		return nil, false
	}

	useMask := color.bitsPerPixel < 32
	if !useMask {
		useMask = true
		for i := 3; i < len(colorPixels); i += 4 {
			if colorPixels[i] != 0 {
				useMask = false
				break
			}
		}
	}

	var maskPixels []byte
	if useMask && info.mask != 0 {
		if pixels, ok := c.dibPixels(info.mask, width, height); ok {
			maskPixels = pixels
		}
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			source := (y*width + x) * 4
			target := img.PixOffset(x, y)
			// GetDIBits 输出 BGRA，image.NRGBA 需要 R、G、B、A。
			img.Pix[target+0] = colorPixels[source+2]
			img.Pix[target+1] = colorPixels[source+1]
			img.Pix[target+2] = colorPixels[source+0]
			switch {
			case !useMask:
				img.Pix[target+3] = colorPixels[source+3]
			case maskPixels != nil:
				// 掩码中的白色位表示背景透明。
				if maskPixels[source] != 0 || maskPixels[source+1] != 0 || maskPixels[source+2] != 0 {
					img.Pix[target+3] = 0
				} else {
					img.Pix[target+3] = 0xff
				}
			default:
				img.Pix[target+3] = 0xff
			}
		}
	}
	return img, true
}

// monochromeIcon 处理没有彩色位图的单色图标：掩码上半是 AND，下半是 XOR。
func (c *iconConverter) monochromeIcon(info iconInfo) (*image.NRGBA, bool) {
	if info.mask == 0 {
		return nil, false
	}

	var mask bitmap
	if callProc(
		procGetObjectW.Addr(),
		uintptr(info.mask),
		uintptr(unsafe.Sizeof(mask)),
		uintptr(unsafe.Pointer(&mask)),
	) == 0 {
		return nil, false
	}
	width, height := int(mask.width), int(mask.height)
	if width <= 0 || height <= 1 || width > 1024 || height > 2048 || height%2 != 0 {
		return nil, false
	}
	height /= 2
	if height == 0 {
		return nil, false
	}

	pixels, ok := c.dibPixels(info.mask, width, height*2)
	if !ok {
		return nil, false
	}

	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			and := (y*width + x) * 4
			xor := ((y+height)*width + x) * 4
			target := img.PixOffset(x, y)
			if pixels[and] != 0 {
				// AND 位为 1 表示保留背景，即透明。
				img.Pix[target+3] = 0
				continue
			}
			gray := byte(0)
			if pixels[xor] != 0 {
				gray = 0xff
			}
			img.Pix[target+0] = gray
			img.Pix[target+1] = gray
			img.Pix[target+2] = gray
			img.Pix[target+3] = 0xff
		}
	}
	return img, true
}

// dibPixels 把位图按自上而下、32 位 BGRA 读入缓冲区。
func (c *iconConverter) dibPixels(source win.Handle, width, height int) ([]byte, bool) {
	var info bitmapInfo
	info.header = bitmapInfoHeader{
		size:        uint32(unsafe.Sizeof(bitmapInfoHeader{})),
		width:       int32(width),
		height:      -int32(height), // 负高度表示自上而下，避免额外翻转。
		planes:      1,
		bitCount:    32,
		compression: biRGB,
		sizeImage:   uint32(width * height * 4),
	}

	pixels := make([]byte, width*height*4)
	lines := callProc(
		procGetDIBits.Addr(),
		uintptr(c.memory),
		uintptr(source),
		0,
		uintptr(height),
		uintptr(unsafe.Pointer(&pixels[0])),
		uintptr(unsafe.Pointer(&info)),
		0, // DIB_RGB_COLORS
	)
	if lines == 0 {
		return nil, false
	}
	return pixels, true
}

// scaleIcon 把图标调整为统一的正方形尺寸。SHDefExtractIconW 通常已返回请求的
// 尺寸，这里只处理少数直接返回原始位图大小的来源。
func scaleIcon(source *image.NRGBA, edge int) *image.NRGBA {
	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width == edge && height == edge {
		return source
	}

	scaled := image.NewNRGBA(image.Rect(0, 0, edge, edge))
	for y := range edge {
		sourceY := y * height / edge
		for x := range edge {
			sourceX := x * width / edge
			from := source.PixOffset(bounds.Min.X+sourceX, bounds.Min.Y+sourceY)
			to := scaled.PixOffset(x, y)
			copy(scaled.Pix[to:to+4], source.Pix[from:from+4])
		}
	}
	return scaled
}
