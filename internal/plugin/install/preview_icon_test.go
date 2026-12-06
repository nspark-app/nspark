package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// makePNG 生成指定尺寸的纯色测试 PNG。
func makePNG(t *testing.T, width, height int) []byte {
	t.Helper()

	img := image.NewGray(image.Rect(0, 0, width, height))

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode PNG %dx%d error = %v", width, height, err)
	}

	return buf.Bytes()
}

// makeNoisyPNG 生成难以压缩的 PNG，用于触发输出上限。
func makeNoisyPNG(t *testing.T, width, height int) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	state := uint32(0x12345678)
	for i := range img.Pix {
		state = state*1664525 + 1013904223
		img.Pix[i] = byte(state >> 24)
	}

	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode noisy PNG error = %v", err)
	}

	return buf.Bytes()
}

// makeJPEG 生成指定尺寸的测试 JPEG。
func makeJPEG(t *testing.T, width, height int) []byte {
	t.Helper()

	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for i := range img.Pix {
		img.Pix[i] = byte(i)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode JPEG error = %v", err)
	}

	return buf.Bytes()
}

// writeIconFile 在测试目录写入图标文件并返回完整路径。
func writeIconFile(t *testing.T, dir, name string, data []byte) string {
	t.Helper()

	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create icon parent error = %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write icon %q error = %v", name, err)
	}

	return path
}

// sessionIconPackage 生成带指定图标的小型 .nspark 包。
func sessionIconPackage(t *testing.T, dir, name, version, iconPath string, iconData []byte) string {
	t.Helper()

	manifestData := strings.Replace(
		manifestJSON("nspark", "bundle.js", iconPath, 1, "0.5.0"),
		`"version": "1.0.0"`, `"version": "`+version+`"`, 1,
	)

	return writePackage(t, dir, name,
		zipEntry{name: "manifest.json", data: []byte(manifestData)},
		zipEntry{name: "bundle.js", data: []byte("console.log('" + version + "');")},
		zipEntry{name: iconPath, data: iconData},
	)
}

// assertIconPNGDimensions 解码 data URI 并检查重新编码的 PNG 尺寸。
func assertIconPNGDimensions(t *testing.T, uri string, width, height int) {
	t.Helper()

	if !strings.HasPrefix(uri, iconDataURIPrefix) {
		t.Fatalf("IconDataURI = %q, want prefix %q", uri, iconDataURIPrefix)
	}
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, iconDataURIPrefix))
	if err != nil {
		t.Fatalf("decode data URI error = %v", err)
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("decode re-encoded icon error = %v", err)
	}
	if format != "png" {
		t.Fatalf("re-encoded format = %q, want png", format)
	}
	if config.Width != width || config.Height != height {
		t.Fatalf("re-encoded size = %dx%d, want %dx%d",
			config.Width, config.Height, width, height)
	}
}

func TestReadIconPNGDataURI(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dir := t.TempDir()
	data := makePNG(t, 4, 4)
	writeIconFile(t, dir, "assets/icon.png", data)

	read, err := readIconData(ctx, dir, "assets/icon.png")
	if err != nil {
		t.Fatalf("readIconData() error = %v", err)
	}
	if !bytes.Equal(read, data) {
		t.Fatalf("readIconData() returned %d bytes, want %d", len(read), len(data))
	}

	uri, err := encodeIconDataURI(ctx, read)
	if err != nil {
		t.Fatalf("encodeIconDataURI() error = %v", err)
	}
	assertIconPNGDimensions(t, uri, 4, 4)
}

func TestEncodeIconJPEG(t *testing.T) {
	t.Parallel()

	uri, err := encodeIconDataURI(context.Background(), makeJPEG(t, 5, 3))
	if err != nil {
		t.Fatalf("encodeIconDataURI(JPEG) error = %v", err)
	}
	assertIconPNGDimensions(t, uri, 5, 3)
}

func TestEncodeIconRejectsBrokenData(t *testing.T) {
	t.Parallel()

	_, err := encodeIconDataURI(context.Background(), []byte("not an image"))
	if !errors.Is(err, errIconUnsupported) {
		t.Fatalf("encodeIconDataURI(broken) error = %v, want errIconUnsupported", err)
	}
}

func TestReadIconRejectsOversizedInput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeIconFile(t, dir, "icon.png", bytes.Repeat([]byte{0xAB}, maxIconInputBytes+1))

	_, err := readIconData(context.Background(), dir, "icon.png")
	if !errors.Is(err, errIconTooLarge) {
		t.Fatalf("readIconData(oversized) error = %v, want errIconTooLarge", err)
	}
}

func TestEncodeIconRejectsOversizedDimensions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		width, height int
	}{
		{name: "side over limit", width: maxIconSide + 1, height: 1},
		{name: "pixels over limit", width: maxIconSide, height: maxIconSide/4 + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := encodeIconDataURI(context.Background(), makePNG(t, tt.width, tt.height))
			if !errors.Is(err, errIconTooLarge) {
				t.Fatalf("encodeIconDataURI(%dx%d) error = %v, want errIconTooLarge",
					tt.width, tt.height, err)
			}
		})
	}
}

// TestEncodeIconLimitCountsPNGBytes 不把 base64 开销错误计入 PNG 字节限额。
func TestEncodeIconLimitCountsPNGBytes(t *testing.T) {
	t.Parallel()

	data := makeNoisyPNG(t, 480, 480)
	if len(data) > maxIconInputBytes {
		t.Fatalf("test input exceeds limit: %d bytes", len(data))
	}
	uri, err := encodeIconDataURI(context.Background(), data)
	if err != nil {
		t.Fatalf("valid PNG output rejected: %v", err)
	}
	encoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, iconDataURIPrefix))
	if err != nil {
		t.Fatalf("decode data URI: %v", err)
	}
	if len(encoded) > maxIconOutputBytes || len(uri) <= maxIconOutputBytes {
		t.Fatalf("test did not exercise PNG/URI boundary: png=%d uri=%d", len(encoded), len(uri))
	}
	assertIconPNGDimensions(t, uri, 480, 480)
}

func TestEncodeIconRejectsOversizedOutput(t *testing.T) {
	t.Parallel()

	_, err := encodeIconDataURI(context.Background(), makeNoisyPNG(t, 512, 512))
	if !errors.Is(err, errIconTooLarge) {
		t.Fatalf("encodeIconDataURI(noisy) error = %v, want errIconTooLarge", err)
	}
}

func TestReadIconRejectsSymlink(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeIconFile(t, dir, "real.png", makePNG(t, 2, 2))
	if err := os.Symlink("real.png", filepath.Join(dir, "icon.png")); err != nil {
		t.Skipf("cannot create symlink for test: %v", err)
	}

	_, err := readIconData(context.Background(), dir, "icon.png")
	if !errors.Is(err, errIconUnsafe) {
		t.Fatalf("readIconData(symlink) error = %v, want errIconUnsafe", err)
	}
}

func TestReadIconRejectsDirectorySymlink(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	dir := filepath.Join(base, "staging")
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatalf("create staging dirs error = %v", err)
	}
	realDir := filepath.Join(base, "real-assets")
	writeIconFile(t, realDir, "icon.png", makePNG(t, 2, 2))
	if err := os.Remove(filepath.Join(dir, "assets")); err != nil {
		t.Fatalf("remove placeholder assets error = %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(dir, "assets")); err != nil {
		t.Skipf("cannot create directory symlink for test: %v", err)
	}

	_, err := readIconData(context.Background(), dir, "assets/icon.png")
	if !errors.Is(err, errIconUnsafe) {
		t.Fatalf("readIconData(directory symlink) error = %v, want errIconUnsafe", err)
	}
}

func TestLoadPreviewIconFallsBack(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeIconFile(t, dir, "broken.png", []byte("broken"))
	prepared := &Prepared{
		parent: filepath.Dir(dir),
		dir:    dir,
		value:  manifest.Manifest{Icon: "broken.png"},
	}

	uri, err := loadPreviewIcon(context.Background(), prepared)
	if err != nil || uri != "" {
		t.Fatalf("loadPreviewIcon(broken) = %q, %v; want empty without error", uri, err)
	}

	prepared.value = manifest.Manifest{Icon: "missing.png"}
	uri, err = loadPreviewIcon(context.Background(), prepared)
	if err != nil || uri != "" {
		t.Fatalf("loadPreviewIcon(missing) = %q, %v; want empty without error", uri, err)
	}
}

func TestIconContextCancellation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	data := makePNG(t, 2, 2)
	writeIconFile(t, dir, "icon.png", data)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := readIconData(ctx, dir, "icon.png"); !errors.Is(err, context.Canceled) {
		t.Fatalf("readIconData(canceled) error = %v, want context.Canceled", err)
	}
	if _, err := encodeIconDataURI(ctx, data); !errors.Is(err, context.Canceled) {
		t.Fatalf("encodeIconDataURI(canceled) error = %v, want context.Canceled", err)
	}

	prepared := &Prepared{
		parent: filepath.Dir(dir),
		dir:    dir,
		value:  manifest.Manifest{Icon: "icon.png"},
	}
	if _, err := loadPreviewIcon(ctx, prepared); !errors.Is(err, context.Canceled) {
		t.Fatalf("loadPreviewIcon(canceled) error = %v, want context.Canceled", err)
	}
}

func TestSessionPreviewIconIntegration(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	pkg := sessionIconPackage(t, sourceDir, "demo.nspark", "1.0.0",
		"assets/icon.png", makePNG(t, 4, 4))
	session := prepareSession(t, store, pkg)
	defer closeSession(t, session)

	assertIconPNGDimensions(t, session.Preview().IconDataURI, 4, 4)
}

func TestSessionBrokenIconDoesNotBlockInstall(t *testing.T) {
	t.Parallel()
	requireStorePlatform(t)

	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Store.Close() error = %v", err)
		}
	}()

	pkg := sessionIconPackage(t, sourceDir, "demo.nspark", "1.0.0",
		"assets/icon.png", []byte("not an image"))
	session := prepareSession(t, store, pkg)
	defer closeSession(t, session)

	if uri := session.Preview().IconDataURI; uri != "" {
		t.Fatalf("broken icon IconDataURI = %q, want empty", uri)
	}

	result, err := session.Confirm(ctx)
	if err != nil || !result.Committed {
		t.Fatalf("Confirm() = %+v, %v; broken icon must not block install", result, err)
	}
}
