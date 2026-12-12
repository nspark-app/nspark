package synccredential

import (
	"errors"
	"fmt"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestCredentialWNativeLayout(test *testing.T) {
	var native credentialW
	wantSize := uintptr(80)
	wantBlobOffset := uintptr(40)
	wantPersistOffset := uintptr(48)
	wantUserOffset := uintptr(72)
	if unsafe.Sizeof(uintptr(0)) == 4 {
		wantSize, wantBlobOffset, wantPersistOffset, wantUserOffset = 52, 28, 32, 48
	}
	if unsafe.Sizeof(native) != wantSize || unsafe.Offsetof(native.CredentialBlob) != wantBlobOffset {
		test.Fatal("credential blob ABI layout mismatch")
	}
	if unsafe.Offsetof(native.Persist) != wantPersistOffset || unsafe.Offsetof(native.UserName) != wantUserOffset {
		test.Fatal("credential metadata ABI layout mismatch")
	}
}

func TestCredentialErrorHidesSystemDetails(test *testing.T) {
	for name, scenario := range map[string]struct {
		err  error
		want error
	}{
		"not found":         {err: windows.ERROR_NOT_FOUND, want: ErrNotFound},
		"wrapped not found": {err: fmt.Errorf("private-value: %w", windows.ERROR_NOT_FOUND), want: ErrNotFound},
		"access denied":     {err: windows.ERROR_ACCESS_DENIED, want: ErrUnavailable},
		"no logon session":  {err: windows.ERROR_NO_SUCH_LOGON_SESSION, want: ErrUnavailable},
		"unknown":           {err: errors.New("private-value"), want: ErrUnavailable},
		"no error":          {want: ErrUnavailable},
	} {
		test.Run(name, func(subtest *testing.T) {
			if err := credentialError(scenario.err); err != scenario.want {
				subtest.Fatalf("credentialError: %v", err)
			}
		})
	}
}
