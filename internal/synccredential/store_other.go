//go:build !windows

package synccredential

type unsupportedBackend struct{}

func newPlatformBackend() backend {
	return unsupportedBackend{}
}

func (unsupportedBackend) get(string) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

func (unsupportedBackend) set(string, []byte) error {
	return ErrUnsupportedPlatform
}

func (unsupportedBackend) delete(string) error {
	return ErrUnsupportedPlatform
}
