package synccredential

import (
	"bytes"
	"errors"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	credentialTypeGeneric         = 1
	credentialPersistLocalMachine = 2
)

var (
	credentialDLL = windows.NewLazySystemDLL("advapi32.dll")
	credRead      = credentialDLL.NewProc("CredReadW")
	credWrite     = credentialDLL.NewProc("CredWriteW")
	credDelete    = credentialDLL.NewProc("CredDeleteW")
	credFree      = credentialDLL.NewProc("CredFree")

	credentialAPIReady = sync.OnceValue(func() error {
		for _, procedure := range []*windows.LazyProc{credRead, credWrite, credDelete, credFree} {
			if err := procedure.Find(); err != nil {
				return ErrUnavailable
			}
		}
		return nil
	})
)

// credentialW 保持 Win32 CREDENTIALW 的字段顺序与指针对齐。
// 原生布局见 https://learn.microsoft.com/windows/win32/api/wincred/ns-wincred-credentialw 。
type credentialW struct {
	Flags              uint32
	Type               uint32
	TargetName         *uint16
	Comment            *uint16
	LastWritten        windows.Filetime
	CredentialBlobSize uint32
	CredentialBlob     *byte
	Persist            uint32
	AttributeCount     uint32
	Attributes         unsafe.Pointer
	TargetAlias        *uint16
	UserName           *uint16
}

type windowsBackend struct{}

func newPlatformBackend() backend {
	return windowsBackend{}
}

func (windowsBackend) get(target string) ([]byte, error) {
	if err := credentialAPIReady(); err != nil {
		return nil, err
	}
	wideTarget, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return nil, ErrInvalidInput
	}
	var native *credentialW
	success, _, callErr := credRead.Call(
		uintptr(unsafe.Pointer(wideTarget)), credentialTypeGeneric, 0, uintptr(unsafe.Pointer(&native)),
	)
	runtime.KeepAlive(wideTarget)
	if success == 0 {
		return nil, credentialError(callErr)
	}
	if native == nil {
		return nil, ErrInvalidCredential
	}
	defer credFree.Call(uintptr(unsafe.Pointer(native)))
	if native.Type != credentialTypeGeneric || native.Persist != credentialPersistLocalMachine {
		return nil, ErrInvalidCredential
	}
	if native.CredentialBlobSize == 0 || native.CredentialBlobSize > MaxSecretBytes || native.CredentialBlob == nil {
		return nil, ErrInvalidCredential
	}
	secret := unsafe.Slice(native.CredentialBlob, int(native.CredentialBlobSize))
	defer clear(secret)
	return bytes.Clone(secret), nil
}

func (windowsBackend) set(target string, secret []byte) error {
	if err := credentialAPIReady(); err != nil {
		return err
	}
	wideTarget, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return ErrInvalidInput
	}
	// 不把输入或其清理责任交给原生 API，也不把账号或 URL 放进可见元数据。
	blob := bytes.Clone(secret)
	defer clear(blob)
	native := credentialW{
		Type: credentialTypeGeneric, TargetName: wideTarget,
		CredentialBlobSize: uint32(len(blob)), CredentialBlob: unsafe.SliceData(blob),
		Persist: credentialPersistLocalMachine,
	}
	success, _, callErr := credWrite.Call(uintptr(unsafe.Pointer(&native)), 0)
	runtime.KeepAlive(native)
	runtime.KeepAlive(blob)
	if success == 0 {
		return credentialError(callErr)
	}
	return nil
}

func (windowsBackend) delete(target string) error {
	if err := credentialAPIReady(); err != nil {
		return err
	}
	wideTarget, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return ErrInvalidInput
	}
	success, _, callErr := credDelete.Call(uintptr(unsafe.Pointer(wideTarget)), credentialTypeGeneric, 0)
	runtime.KeepAlive(wideTarget)
	if success == 0 {
		return credentialError(callErr)
	}
	return nil
}

func credentialError(err error) error {
	if errors.Is(err, windows.ERROR_NOT_FOUND) {
		return ErrNotFound
	}
	// 不透传系统错误的目标名、账号或秘密，也不把服务不可用当作凭据不存在。
	return ErrUnavailable
}
