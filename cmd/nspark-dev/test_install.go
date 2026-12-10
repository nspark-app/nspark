package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// installWriter 是演练所需的写入边界，不暴露文件系统或运行权限。
type installWriter interface {
	Prepare(context.Context, string, install.Policy) (*install.Prepared, error)
	Commit(context.Context, *install.Prepared, string) (install.CommitResult, error)
}

// installReader 是提交后校验及重新打开目录时使用的只读边界。
type installReader interface {
	Lookup(string) (catalog.Record, bool)
	Snapshot() []catalog.Record
}

// localInstallStore 合并安装演练的最小边界，便于注入打开和关闭失败。
type localInstallStore interface {
	installWriter
	installReader
	io.Closer
}

type openInstallFunc func(context.Context, string) (localInstallStore, error)

// openInstallStore 不把失败时的空 Store 指针放入接口。
func openInstallStore(ctx context.Context, root string) (localInstallStore, error) {
	store, err := install.OpenStore(ctx, root)
	if err != nil {
		return nil, err
	}
	return store, nil
}

// runTestInstall 只在新的临时安装根中演练，不提供正式用户根目录参数。
func runTestInstall(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	opts, err := parseLocalPackageFlags("test-install", args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	if err := testInstallIn(ctx, opts, openInstallStore, stdout, ""); err != nil {
		fmt.Fprintf(stderr, "nspark-dev test-install: %s\n", sanitizeTerminal(err.Error()))
		return exitFailure
	}
	return exitOK
}

// testInstallIn 创建自有临时根，演练提交、重新打开及更新，释放完资源才输出成功。
// tempBase 仅供本地测试隔离使用，命令行不接受任意安装根。
func testInstallIn(ctx context.Context, opts localPackageOptions, open openInstallFunc, stdout io.Writer, tempBase string) (retErr error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(tempBase, "nspark-dev-install-*")
	if err != nil {
		return fmt.Errorf("创建临时安装根失败: %w", err)
	}
	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		// 此时目录尚为空，只删除刚创建的目录本身。
		return errors.Join(fmt.Errorf("打开临时目录父根失败: %w", err), os.Remove(dir))
	}
	name := filepath.Base(dir)

	var store localInstallStore
	var released, retain bool
	defer func() {
		if !released {
			retErr = errors.Join(retErr, releaseTestInstall(parent, name, store, retain))
		}
	}()

	store, err = open(ctx, dir)
	if err != nil {
		return fmt.Errorf("打开临时安装目录失败: %w", err)
	}
	policy := newDevPolicy(opts.hostAPIVersion, opts.nsgoVersion, opts.capabilities)
	first, err := commitTestPackage(ctx, store, opts.filename, policy, "", "")
	if err != nil {
		retain = shouldRetainInstall(err)
		return err
	}
	// D-31：首装默认启用只控制之后的搜索/运行入口，不代表能力授权。
	// 演练只提交并读取元数据，从不创建运行会话或执行包内代码。
	if !first.Enabled {
		retain = true
		return errors.New("首次安装演练应遵循默认启用策略")
	}
	if err := verifyTestCatalog(store, first); err != nil {
		retain = true
		return err
	}
	// 重新打开前必须释放写入锁；关闭失败时保留现场，不递归删除可能仍在使用的目录。
	reopen := func() error {
		previous := store
		store = nil
		if err := previous.Close(); err != nil {
			retain = true
			return fmt.Errorf("关闭临时安装目录失败，已保留现场: %w", err)
		}
		next, err := open(ctx, dir)
		if err != nil {
			// 目录已经含有已提交版本；重新打开失败时保留证据供诊断。
			retain = true
			return fmt.Errorf("重新打开临时安装目录失败，已保留现场: %w", err)
		}
		store = next
		return nil
	}
	if err := reopen(); err != nil {
		return err
	}
	if err := verifyTestCatalog(store, first); err != nil {
		retain = true
		return err
	}

	if opts.update != "" {
		updated, err := commitTestPackage(ctx, store, opts.update, policy, first.TransactionID, first.Manifest.ID)
		if err != nil {
			retain = shouldRetainInstall(err)
			return err
		}
		if updated.Enabled != first.Enabled {
			retain = true
			return errors.New("更新演练不应改变已有启用状态")
		}
		if err := verifyTestCatalog(store, updated); err != nil {
			retain = true
			return err
		}
		if err := reopen(); err != nil {
			return err
		}
		if err := verifyTestCatalog(store, updated); err != nil {
			retain = true
			return err
		}
		// 更新不能删除旧版本；此处只检查目录，不读取或执行 bundle。
		oldPath := filepath.Join(name, filepath.FromSlash(first.Directory))
		info, err := parent.Stat(oldPath)
		if err != nil {
			return fmt.Errorf("更新后旧版本未保留: %w", err)
		}
		if !info.IsDir() {
			return errors.New("更新后的旧版本路径不是目录")
		}
	}

	cleanupErr := releaseTestInstall(parent, name, store, retain)
	released = true
	if cleanupErr != nil {
		return cleanupErr
	}
	message := "安装演练通过: 首装已启用但未执行，版本提交与目录重新读取通过，临时文件已清理"
	if opts.update != "" {
		message = "安装与更新演练通过: 首装已启用且更新保留该状态；旧版本已保留且未执行插件，临时文件已清理"
	}
	if _, err := fmt.Fprintln(stdout, message); err != nil {
		return fmt.Errorf("写入安装演练结果失败: %w", err)
	}
	return nil
}

// commitTestPackage 复用正式安装准备和提交；Prepared 无论成功失败都显式释放。
func commitTestPackage(ctx context.Context, store installWriter, filename string, policy install.Policy,
	expectedTransactionID, expectedPluginID string,
) (_ catalog.Record, retErr error) {
	prepared, err := store.Prepare(ctx, filename, policy)
	if prepared != nil {
		// 准备失败也可能交回 cleanup-only owner，必须在检查错误前接住它。
		defer func() {
			if err := prepared.Close(); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("关闭演练准备结果失败: %w", err))
			}
		}()
	}
	if err != nil {
		return catalog.Record{}, fmt.Errorf("准备演练包失败: %w", err)
	}
	if expectedPluginID != "" && prepared.Manifest().ID != expectedPluginID {
		return catalog.Record{}, errors.New("更新演练包必须与初始包使用同一插件 ID")
	}
	result, err := store.Commit(ctx, prepared, expectedTransactionID)
	if err != nil {
		return catalog.Record{}, fmt.Errorf("提交演练包失败: %w", err)
	}
	if !result.Committed {
		return catalog.Record{}, errors.New("安装提交未确认生效")
	}
	return result.Record, nil
}

// shouldRetainInstall 保留提交状态不确定或已发布但清理失败的现场，供恢复诊断。
func shouldRetainInstall(err error) bool {
	var commitErr *install.CommitError
	if !errors.As(err, &commitErr) {
		return false
	}

	return commitErr.State != install.CommitNotCommitted
}

// verifyTestCatalog 验证公开快照与重新读取记录一致，不依赖 Store 内部字段。
func verifyTestCatalog(store installReader, expected catalog.Record) error {
	found, ok := store.Lookup(expected.Manifest.ID)
	if !ok {
		return errors.New("提交后的插件未出现在目录中")
	}
	want, err := catalog.Encode(expected)
	if err != nil {
		return fmt.Errorf("提交结果记录无效: %w", err)
	}
	got, err := catalog.Encode(found)
	if err != nil {
		return fmt.Errorf("目录记录无效: %w", err)
	}
	if !bytes.Equal(got, want) {
		return errors.New("目录记录与提交结果不一致")
	}
	records := store.Snapshot()
	if len(records) != 1 {
		return fmt.Errorf("演练目录应有一个插件，实际有 %d 个", len(records))
	}
	got, err = catalog.Encode(records[0])
	if err != nil {
		return fmt.Errorf("目录快照无效: %w", err)
	}
	if !bytes.Equal(got, want) {
		return errors.New("目录快照与提交结果不一致")
	}
	return nil
}

// releaseTestInstall 先关闭 Store，再通过父根只清理本命令创建的临时子目录。
// Store 关闭失败或 retain=true 时不删除现场；父根本身仍需释放。
func releaseTestInstall(parent *os.Root, name string, store localInstallStore, retain bool) error {
	var errs []error
	if store != nil {
		if err := store.Close(); err != nil {
			errs = append(errs, fmt.Errorf("关闭临时安装目录失败，已保留现场: %w", err))
			retain = true
		}
	}
	if !retain {
		if err := parent.RemoveAll(name); err != nil {
			errs = append(errs, fmt.Errorf("清理临时安装根失败: %w", err))
		}
	}
	if err := parent.Close(); err != nil {
		errs = append(errs, fmt.Errorf("关闭临时目录父根失败: %w", err))
	}
	return errors.Join(errs...)
}

func printTestInstallUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev test-install [选项] <package.nspp>

在新的隔离临时安装目录中演练首次安装（默认启用）、目录重新读取及可选更新。
启用只控制后续搜索/运行入口，不授予能力；不修改正式用户安装目录、不执行插件、不联网。
演练通过后清理临时文件；写入锁关闭失败时保留现场并报告错误。

选项:
  -host-api uint
        调用方提供的宿主 Host API 正整数版本，必须显式给出
  -nsgo string
        调用方提供的精确 NSGo 版本，必须显式给出，例如 0.5.0
  -capability name
        宿主支持的能力，可重复；默认空集合，不代表授权
  -update package.nspp
        可选：在同一临时目录演练同 ID 新版本更新并检查旧版本保留

退出码:
  0  演练通过且临时资源已释放
  1  校验、提交、目录读取、I/O 或清理失败
  2  参数或用法错误
`)
}
