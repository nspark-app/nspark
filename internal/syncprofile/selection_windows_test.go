package syncprofile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
)

func TestSelectedProfilePreservesTargetsAcrossSwitchAndReopen(test *testing.T) {
	ctx := test.Context()
	home := test.TempDir()
	legacy := createProfile(test, home)
	if err := legacy.Close(); err != nil {
		test.Fatal(err)
	}
	first, err := OpenSelected(ctx, home)
	if err != nil {
		test.Fatal(err)
	}
	defer first.Close()
	if first.ID() != legacy.ID() {
		test.Fatal("未沿用单目标目录中的原身份")
	}
	operation, cancel := context.WithCancel(ctx)
	second, err := first.Switch(operation, githubTarget())
	cancel()
	if err != nil {
		test.Fatal(err)
	}
	defer second.Close()
	if err := first.Check(ctx); !errors.Is(err, ErrChanged) {
		test.Fatalf("旧目标仍可使用: %v", err)
	}
	if second.ID() == first.ID() || second.Target() != githubTarget() || second.Check(ctx) != nil {
		test.Fatal("切换后身份错误或受单次操作取消影响")
	}
	if targets, err := second.Targets(ctx); err != nil || !slices.Equal(targets, []Target{webDAVTarget(), githubTarget()}) {
		test.Fatalf("未能列出两个独立目标: %v", err)
	}
	if _, err := second.Switch(ctx, webDAVTarget()); !errors.Is(err, syncjournal.ErrLocked) || second.Check(ctx) != nil {
		test.Fatalf("目标仍被锁定时改变了选择: %v", err)
	}
	if err := errors.Join(first.Close(), second.Close()); err != nil {
		test.Fatal(err)
	}
	reopened, err := OpenSelected(ctx, home)
	if err != nil {
		test.Fatal(err)
	}
	defer reopened.Close()
	if reopened.ID() != second.ID() {
		test.Fatal("重启后丢失当前目标")
	}
	original, err := reopened.Switch(ctx, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	defer original.Close()
	if original.ID() != first.ID() || original.Check(ctx) != nil {
		test.Fatal("切回原目标时丢失了身份")
	}
}

func TestSelectedProfileRequiresExplicitEnablement(test *testing.T) {
	ctx, home := test.Context(), test.TempDir()
	first, err := CreateSelected(ctx, home, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	defer first.Close()
	options := connectionOptions(test, first, nil)
	reads := 0
	options.Credentials = credentialFunc(func(string) ([]byte, error) {
		reads++
		return []byte("test-access"), nil
	})
	if _, err := first.Connect(ctx, options); !errors.Is(err, syncflow.ErrDisabled) || reads != 0 {
		test.Fatalf("未主动启用时读取了访问凭据: %v", err)
	}
	if err := first.SetEnabled(ctx, true); err != nil {
		test.Fatal(err)
	}
	connection, err := first.Connect(ctx, options)
	if err != nil || reads != 1 {
		test.Fatalf("启用后未能连接: %v", err)
	}
	if err := first.SetEnabled(ctx, false); err != nil {
		test.Fatal(err)
	}
	if _, err := connection.ReadApplied(ctx, nil); !errors.Is(err, syncflow.ErrDisabled) {
		test.Fatalf("停用后旧连接仍可使用: %v", err)
	}
	if err := first.SetEnabled(ctx, true); err != nil {
		test.Fatal(err)
	}
	second, err := first.Switch(ctx, githubTarget())
	if err != nil {
		test.Fatal(err)
	}
	defer second.Close()
	if enabled, err := second.Enabled(ctx); err != nil || enabled {
		test.Fatalf("新目标继承了其他目标的开关: %v", err)
	}
	if err := first.Close(); err != nil {
		test.Fatal(err)
	}
	original, err := second.Switch(ctx, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	defer original.Close()
	if enabled, err := original.Enabled(ctx); err != nil || !enabled {
		test.Fatalf("切回后丢失启用状态: %v", err)
	}
	if err := saveDocument(ctx, original.root, enabledFilename, second.document); err != nil {
		test.Fatal(err)
	}
	if _, err := original.Connect(ctx, options); !errors.Is(err, ErrChanged) || reads != 1 {
		test.Fatalf("启用记录错配时仍读取了凭据: %v", err)
	}
}

func TestSelectedProfileRejectsBrokenSelection(test *testing.T) {
	for _, scenario := range []string{"missing selection", "broken selection", "missing profile"} {
		test.Run(scenario, func(test *testing.T) {
			ctx, home := test.Context(), test.TempDir()
			first, err := CreateSelected(ctx, home, webDAVTarget())
			if err != nil {
				test.Fatal(err)
			}
			defer first.Close()
			second, err := first.Switch(ctx, githubTarget())
			if err != nil {
				test.Fatal(err)
			}
			if err := errors.Join(first.Close(), second.Close()); err != nil {
				test.Fatal(err)
			}
			path := filepath.Join(home, selectionFilename)
			switch scenario {
			case "missing selection":
				err = os.Remove(path)
			case "broken selection":
				err = os.WriteFile(path, []byte("{}"), 0o600)
			case "missing profile":
				directory, dirErr := targetDirectory(ctx, home, githubTarget())
				if dirErr != nil {
					test.Fatal(dirErr)
				}
				err = os.Remove(filepath.Join(directory, profileFilename))
			}
			if err != nil {
				test.Fatal(err)
			}
			if opened, err := OpenSelected(ctx, home); !errors.Is(err, ErrInvalidProfile) || opened != nil {
				test.Fatalf("损坏的选择被当作其他目标或未配置: %v", err)
			}
		})
	}
}

func TestSelectedProfileProtectsPendingRecovery(test *testing.T) {
	ctx, home := test.Context(), test.TempDir()
	profile, err := CreateSelected(ctx, home, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	defer profile.Close()
	cipher, err := syncproto.NewCipher(2)
	if err != nil {
		test.Fatal(err)
	}
	sealed, err := cipher.Seal(ctx, []byte("sync-test-passphrase"), syncproto.Plaintext{Generation: "test-generation", Data: []byte(`{}`)})
	if err != nil {
		test.Fatal(err)
	}
	if _, err := profile.journal.Stage(ctx, "", syncjournal.Pending{Before: sealed, Candidate: sealed, RequireAbsent: true}); err != nil {
		test.Fatal(err)
	}
	if _, err := profile.Switch(ctx, githubTarget()); !errors.Is(err, syncflow.ErrRecoveryRequired) {
		test.Fatalf("切换绕过了待恢复日志: %v", err)
	}
	if pending, err := profile.HasPendingRecovery(ctx); err != nil || !pending {
		test.Fatal("切换失败后丢失了原日志")
	}
}

func TestSelectedProfileCanSelectPendingRecoveryForInspection(test *testing.T) {
	ctx, home := test.Context(), test.TempDir()
	profile, err := CreateSelected(ctx, home, webDAVTarget())
	if err != nil {
		test.Fatal(err)
	}
	second, err := profile.Switch(ctx, githubTarget())
	if err != nil {
		test.Fatal(err)
	}
	cipher, err := syncproto.NewCipher(2)
	if err != nil {
		test.Fatal(err)
	}
	sealed, err := cipher.Seal(ctx, []byte("sync-test-passphrase"), syncproto.Plaintext{
		Generation: "test-generation", Data: []byte(`{}`),
	})
	if err != nil {
		test.Fatal(err)
	}
	if _, err := second.journal.Stage(ctx, "", syncjournal.Pending{Before: sealed, Candidate: sealed, RequireAbsent: true}); err != nil {
		test.Fatal(err)
	}
	if err := profile.Close(); err != nil {
		test.Fatal(err)
	}
	if err := second.Close(); err != nil {
		test.Fatal(err)
	}
	next, err := OpenSelected(ctx, home)
	if err != nil {
		test.Fatalf("无法重开待恢复目标进行核对: %v", err)
	}
	defer next.Close()
	if pending, err := next.HasPendingRecovery(ctx); err != nil || !pending {
		test.Fatal("切换后没有保留待核对的恢复现场")
	}
	if _, err := next.Switch(ctx, webDAVTarget()); !errors.Is(err, syncflow.ErrRecoveryRequired) {
		test.Fatalf("待恢复目标允许切出并绕过现场: %v", err)
	}
	_ = profile.Close()
}
