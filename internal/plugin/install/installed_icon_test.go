package install

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// installedIconFixture 只使用隔离 Store 与自制图像，不接触真实用户插件。
func installedIconFixture(t *testing.T, enabled bool, data []byte) (*Store, catalog.Record) {
	t.Helper()
	store, record := bundleFixture(t, enabled)
	writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Icon, data)
	return store, record
}

func TestLoadInstalledThumbnail(test *testing.T) {
	for _, scenario := range []struct {
		name          string
		data          []byte
		width, height int
	}{
		{"横图", makePNG(test, 512, 256), 128, 64},
		{"竖图", makeJPEG(test, 128, 512), 32, 128},
		{"小图不放大", makePNG(test, 7, 5), 7, 5},
		{"细长图", makePNG(test, 1, 2048), 1, 128},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			store, record := installedIconFixture(test, true, scenario.data)
			uri, err := store.LoadInstalledThumbnail(test.Context(), record)
			if err != nil {
				test.Fatal(err)
			}
			assertIconPNGDimensions(test, uri, scenario.width, scenario.height)
		})
	}
}

func TestLoadInstalledIconValidAndDisabled(t *testing.T) {
	for _, tc := range []struct {
		name    string
		enabled bool
		data    []byte
	}{
		{name: "enabled PNG", enabled: true, data: makePNG(t, 4, 3)},
		{name: "disabled PNG", data: makePNG(t, 4, 3)},
		{name: "disabled JPEG", data: makeJPEG(t, 4, 3)},
		{name: "PNG ignores trailing content", enabled: true, data: append(makePNG(t, 4, 3), []byte("not executed")...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := installedIconFixture(t, tc.enabled, tc.data)
			currentPath := filepath.Join(store.rootPath, record.Manifest.ID, currentFilename)
			before, err := os.ReadFile(currentPath)
			if err != nil {
				t.Fatal(err)
			}
			// 已打开 Store 后损坏入口也不能妨碍静态图标展示，更不能运行或放行入口。
			writeBundleFixtureFile(t, versionDir(store.rootPath, record), record.Manifest.Entry, []byte{})
			uri, err := store.LoadInstalledIcon(t.Context(), record)
			if err != nil {
				t.Fatal(err)
			}
			assertIconPNGDimensions(t, uri, 4, 3)
			decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, iconDataURIPrefix))
			if err != nil || bytes.Contains(decoded, []byte("not executed")) {
				t.Fatal("图标没有重新编码，透传了尾随内容")
			}
			after, err := os.ReadFile(currentPath)
			if err != nil || !bytes.Equal(before, after) || !reflect.DeepEqual(store.Snapshot(), []catalog.Record{record}) {
				t.Fatal("图标读取改变了 current 或安装快照")
			}
			if !tc.enabled {
				if _, err := store.ReadBundle(t.Context(), record.Manifest.ID, record.TransactionID, bundleTestPolicy()); !errors.Is(err, ErrPluginDisabled) {
					t.Fatalf("展示图标放宽了禁用插件入口许可：%v", err)
				}
			}
			assertDirEmpty(t, filepath.Join(store.rootPath, stagingDirname))
		})
	}
}

// installedIconNoisyJPEG 在像素上界内生成输入小于 1 MiB、PNG 输出超过 1 MiB 的图像。
func installedIconNoisyJPEG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1024, 1024))
	random := rand.New(rand.NewPCG(1, 2))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = byte(random.Uint32()), byte(random.Uint32()), byte(random.Uint32()), 255
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	if out.Len() > maxIconInputBytes {
		t.Fatal("测试 JPEG 输入意外超过上界")
	}
	return out.Bytes()
}

func TestLoadInstalledIconImageLimits(t *testing.T) {
	var gifData bytes.Buffer
	if err := gif.Encode(&gifData, image.NewGray(image.Rect(0, 0, 2, 2)), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		data []byte
		want error
	}{
		{name: "broken", data: []byte("not an image"), want: errIconUnsupported},
		{name: "SVG", data: []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), want: errIconUnsupported},
		{name: "GIF decoder registered", data: gifData.Bytes(), want: errIconUnsupported},
		{name: "empty", data: []byte{}, want: errIconUnsafe},
		{name: "input limit", data: bytes.Repeat([]byte{0}, maxIconInputBytes+1), want: errIconTooLarge},
		{name: "side limit", data: makePNG(t, maxIconSide+1, 1), want: errIconTooLarge},
		{name: "pixel limit", data: makePNG(t, maxIconSide, maxIconSide/4+1), want: errIconTooLarge},
		{name: "output limit", data: installedIconNoisyJPEG(t), want: errIconTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := installedIconFixture(t, false, tc.data)
			uri, err := store.LoadInstalledIcon(t.Context(), record)
			if uri != "" || !errors.Is(err, tc.want) {
				t.Fatalf("LoadInstalledIcon = URI 长度 %d, %v；期望空 URI 与 %v", len(uri), err, tc.want)
			}
		})
	}
}

func TestLoadInstalledIconExactRecordAndCurrent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		disk   bool
		change func(*catalog.Record)
		want   error
	}{
		{name: "stale transaction", change: func(r *catalog.Record) {
			r.TransactionID = strings.Repeat("C", 26)
			r.Directory = r.Manifest.ID + "/versions/" + r.Manifest.Version + "-" + r.TransactionID
		}, want: ErrTransactionConflict},
		{name: "expected enabled changed", change: func(r *catalog.Record) { r.Enabled = !r.Enabled }, want: ErrTransactionConflict},
		{name: "expected source changed", change: func(r *catalog.Record) { r.Source.Name = "other.nspp" }, want: ErrTransactionConflict},
		{name: "expected icon changed", change: func(r *catalog.Record) { r.Manifest.Icon = "assets/other.png" }, want: ErrTransactionConflict},
		{name: "expected path escape", change: func(r *catalog.Record) { r.Directory = "../outside" }, want: catalog.ErrInvalidDirectory},
		{name: "expected icon escape", change: func(r *catalog.Record) { r.Manifest.Icon = "../outside.png" }, want: manifest.ErrInvalidPath},
		{name: "disk source changed", disk: true, change: func(r *catalog.Record) { r.Source.Name = "other.nspp" }, want: ErrTransactionConflict},
		{name: "disk enabled changed", disk: true, change: func(r *catalog.Record) { r.Enabled = !r.Enabled }, want: ErrTransactionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
			changed := record.Clone()
			tc.change(&changed)
			expected := changed
			if tc.disk {
				writeCurrentFile(t, store.rootPath, changed)
				expected = record
			}
			uri, err := store.LoadInstalledIcon(t.Context(), expected)
			if uri != "" || !errors.Is(err, tc.want) {
				t.Fatalf("LoadInstalledIcon = %q, %v；期望空 URI 与 %v", uri, err, tc.want)
			}
		})
	}
}

func TestLoadInstalledIconManifestAndMissingIcon(t *testing.T) {
	for _, name := range []string{"manifest changed", "missing icon", "no declared icon"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
			want := ErrManifestMismatch
			switch name {
			case "manifest changed":
				changed := record.Clone()
				changed.Manifest.Icon = "assets/other.png"
				writeBundleFixtureManifest(t, store.rootPath, changed)
			case "missing icon":
				path := filepath.Join(versionDir(store.rootPath, record), filepath.FromSlash(record.Manifest.Icon))
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				want = ErrMissingIcon
			case "no declared icon":
				record.Manifest.Icon = ""
				writeBundleFixtureManifest(t, store.rootPath, record)
				writeCurrentFile(t, store.rootPath, record)
				if err := store.catalog.Replace([]catalog.Record{record}); err != nil {
					t.Fatal(err)
				}
				want = nil
			}
			uri, err := store.LoadInstalledIcon(t.Context(), record)
			if uri != "" || !errors.Is(err, want) {
				t.Fatalf("LoadInstalledIcon = %q, %v；期望空 URI 与 %v", uri, err, want)
			}
		})
	}
}

func TestLoadInstalledIconRechecksAfterReadAndClosesRoot(t *testing.T) {
	for _, name := range []string{"success", "current changed", "snapshot changed", "canceled after read", "read failed"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var opened *os.Root
			want := error(nil)
			uri, err := store.loadInstalledIcon(ctx, record, func(ctx context.Context, root *os.Root, icon string) (string, error) {
				opened = root
				result, err := readInstalledIcon(ctx, root, icon)
				if err != nil {
					return "", err
				}
				changed := record.Clone()
				changed.Source.Name = "changed.nspp"
				switch name {
				case "current changed":
					writeCurrentFile(t, store.rootPath, changed)
					want = ErrTransactionConflict
				case "snapshot changed":
					if err := store.catalog.Replace([]catalog.Record{changed}); err != nil {
						return "", err
					}
					want = ErrTransactionConflict
				case "canceled after read":
					cancel()
					want = context.Canceled
				case "read failed":
					want = errInjected
					return result, want
				}
				return result, nil
			})
			if want == nil {
				if err != nil {
					t.Fatal(err)
				}
				assertIconPNGDimensions(t, uri, 2, 2)
			} else if uri != "" || !errors.Is(err, want) {
				t.Fatalf("读取后复核 = %q, %v；期望空 URI 与 %v", uri, err, want)
			}
			if opened == nil {
				t.Fatal("没有到达版本读取边界")
			}
			if _, err := opened.Stat("."); err == nil {
				t.Fatal("返回后版本根仍未关闭")
			}
		})
	}
}

func TestReadInstalledIconRejectsUnsafePaths(t *testing.T) {
	t.Parallel()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, tc := range []struct{ name, path string }{
		{name: "parent", path: "../outside.png"},
		{name: "nested parent", path: "assets/../outside.png"},
		{name: "absolute", path: "/outside.png"},
		{name: "drive", path: "C:/outside.png"},
		{name: "UNC", path: "//server/share/outside.png"},
		{name: "backslash", path: `assets\icon.png`},
		{name: "alternate stream", path: "assets/icon.png:private"},
		{name: "file URI", path: "file:///C:/outside.png"},
		{name: "remote URL", path: "https://blocked.invalid/icon.png"},
		{name: "device", path: "assets/CON.png"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uri, err := readInstalledIcon(t.Context(), root, tc.path)
			if uri != "" || !errors.Is(err, errIconUnsafe) {
				t.Fatalf("路径 %q 返回 %q, %v", tc.path, uri, err)
			}
		})
	}
}

// iconWaitContext 在 Store 等待串行令牌时发出确定信号，不靠 Sleep 推断交错。
type iconWaitContext struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (ctx *iconWaitContext) Done() <-chan struct{} {
	ctx.once.Do(func() { close(ctx.waiting) })
	return ctx.Context.Done()
}

func TestLoadInstalledIconCancellationWhileWaiting(t *testing.T) {
	t.Parallel()
	store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store.opsLock <- struct{}{}
	defer func() { <-store.opsLock }()
	observed := &iconWaitContext{Context: ctx, waiting: make(chan struct{})}
	result := make(chan error, 1)
	go func() {
		uri, err := store.LoadInstalledIcon(observed, record)
		if uri != "" {
			err = errors.New("取消等待仍返回图标")
		}
		result <- err
	}()
	select {
	case <-observed.waiting:
	case <-time.After(2 * time.Second):
		t.Fatal("未到达 Store 锁等待边界")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("锁等待没有响应取消")
	}
}

func TestLoadInstalledIconClosedRecoveryAndPreCanceled(t *testing.T) {
	store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if uri, err := store.LoadInstalledIcon(ctx, record); uri != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("预取消读取 = %q, %v", uri, err)
	}
	store.markNeedsRecovery()
	if uri, err := store.LoadInstalledIcon(t.Context(), record); uri != "" || !errors.Is(err, ErrNeedsRecovery) {
		t.Fatalf("待恢复读取 = %q, %v", uri, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if uri, err := store.LoadInstalledIcon(t.Context(), record); uri != "" || !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("关闭后读取 = %q, %v", uri, err)
	}
	var absent *Store
	if uri, err := absent.LoadInstalledIcon(t.Context(), record); uri != "" || !errors.Is(err, ErrStoreClosed) {
		t.Fatalf("空 Store 读取 = %q, %v", uri, err)
	}
}

func TestLoadInstalledIconRejectsLinkedResource(t *testing.T) {
	for _, kind := range []string{"symlink", "junction"} {
		t.Run(kind, func(t *testing.T) {
			store, record := installedIconFixture(t, false, makePNG(t, 2, 2))
			outside := t.TempDir()
			data := makePNG(t, 2, 2)
			writeIconFile(t, outside, "icon.png", data)
			version := versionDir(store.rootPath, record)
			link := filepath.Join(version, "linked")
			if !filepath.IsAbs(link) {
				t.Fatal("测试链接必须是绝对路径")
			}
			rel, err := filepath.Rel(version, link)
			if err != nil || !filepath.IsLocal(rel) || rel == "." {
				t.Fatal("测试链接超出隔离版本根")
			}
			if kind == "symlink" {
				if err := os.Symlink(outside, link); err != nil {
					t.Skipf("本机不能创建测试符号链接，不提权：%v", err)
				}
			} else {
				if runtime.GOOS != "windows" {
					t.Skip("junction 仅用于 Windows")
				}
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				const script = `New-Item -ItemType Junction -Path $env:NSPARK_TEST_ICON_LINK -Target $env:NSPARK_TEST_ICON_TARGET -ErrorAction Stop | Out-Null`
				cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
				cmd.Env = append(os.Environ(), "NSPARK_TEST_ICON_LINK="+link, "NSPARK_TEST_ICON_TARGET="+outside)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("创建隔离 junction：%v\n%s", err, output)
				}
			}
			// 只删除已确认位于隔离根的链接本身，不进入外部目标。
			t.Cleanup(func() {
				if runtime.GOOS != "windows" {
					if err := os.Remove(link); err != nil {
						t.Error(err)
					}
					return
				}
				const script = `Remove-Item -LiteralPath $env:NSPARK_TEST_ICON_LINK -Force -ErrorAction Stop`
				cmd := exec.Command("pwsh", "-NoProfile", "-NonInteractive", "-Command", script)
				cmd.Env = append(os.Environ(), "NSPARK_TEST_ICON_LINK="+link)
				if output, err := cmd.CombinedOutput(); err != nil {
					t.Errorf("关闭隔离链接：%v\n%s", err, output)
				}
			})
			record.Manifest.Icon = "linked/icon.png"
			writeBundleFixtureManifest(t, store.rootPath, record)
			writeCurrentFile(t, store.rootPath, record)
			if err := store.catalog.Replace([]catalog.Record{record}); err != nil {
				t.Fatal(err)
			}
			uri, err := store.LoadInstalledIcon(t.Context(), record)
			if uri != "" || !errors.Is(err, errIconUnsafe) {
				t.Fatalf("链接图标读取 = %q, %v", uri, err)
			}
			actual, err := os.ReadFile(filepath.Join(outside, "icon.png"))
			if err != nil || !bytes.Equal(actual, data) {
				t.Fatal("读取改动了链接目标")
			}
		})
	}
}
