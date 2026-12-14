//go:build windows && integration

package syncflow_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"reflect"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncproto"
	"github.com/nspark-dev/nspark/internal/syncremote"
)

const rotationChildDirectory = "NSPARK_TEST_ROTATION_DIRECTORY"

// 子进程只在远端已确认后暂停。通过管道把模拟服务的密文交给父进程持有，避免随进程丢失。
type interruptedRotation struct {
	*syncjournal.Store
	remote       *memoryRemote
	replaceFirst bool
}

func (journal interruptedRotation) RekeyApplied(ctx context.Context, revision string, baseline, checkpoint []byte) (syncjournal.State, error) {
	if journal.replaceFirst {
		if _, err := journal.Store.RekeyApplied(ctx, revision, baseline, checkpoint); err != nil {
			return syncjournal.State{}, err
		}
	}
	if _, err := fmt.Fprintln(os.Stdout, string(journal.remote.object.Data)); err != nil {
		return syncjournal.State{}, err
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	return syncjournal.State{}, syncjournal.ErrIO
}

func TestRotationCrashChild(test *testing.T) {
	directory := os.Getenv(rotationChildDirectory)
	if directory == "" {
		return
	}
	store, err := syncjournal.Open(directory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer store.Close()
	state, err := store.Load(test.Context())
	if err != nil {
		test.Fatal(err)
	}
	remote := &memoryRemote{exists: true, object: syncremote.Object{Version: "v1", Data: state.Baseline}}
	client, _ := pairedClient(test, remote)
	journal := interruptedRotation{Store: store, remote: remote, replaceFirst: os.Getenv("NSPARK_TEST_ROTATION_STAGE") == "after"}
	_, err = client.RotateRecorded(test.Context(), []byte(testPassphrase), []byte(rotatedPassphrase), journal)
	test.Fatalf("未在预期位置结束测试进程: %v", err)
}

func interruptRotation(test *testing.T, directory, stage string) []byte {
	test.Helper()
	executable, err := os.Executable()
	if err != nil {
		test.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(test.Context(), 20*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestRotationCrashChild$")
	command.Env = append(os.Environ(), rotationChildDirectory+"="+directory, "NSPARK_TEST_ROTATION_STAGE="+stage)
	input, err := command.StdinPipe()
	if err != nil {
		test.Fatal(err)
	}
	defer input.Close()
	output, err := command.StdoutPipe()
	if err != nil {
		test.Fatal(err)
	}
	if err := command.Start(); err != nil {
		test.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	data, err := bufio.NewReader(io.LimitReader(output, syncproto.MaxSealedBytes+1)).ReadBytes('\n')
	if err != nil {
		test.Fatalf("等待换钥提交点失败: %v", err)
	}
	if _, err := syncproto.Decode(data); err != nil {
		test.Fatalf("子进程未交付远端密文: %v", err)
	}
	if err := command.Process.Kill(); err != nil {
		test.Fatal(err)
	}
	var exitErr *exec.ExitError
	if err := command.Wait(); !errors.As(err, &exitErr) || ctx.Err() != nil {
		test.Fatalf("未能在换钥提交点强制结束子进程: %v", err)
	}
	return data
}

func TestRotationRecoveryAfterForcedTermination(test *testing.T) {
	for _, stage := range []string{"before", "after"} {
		test.Run(stage, func(test *testing.T) {
			directory := test.TempDir()
			store, err := syncjournal.Open(directory, appliedProfile)
			if err != nil {
				test.Fatal(err)
			}
			defer store.Close()
			_, before := prepareRotation(test, &memoryRemote{}, &journalSpy{Store: store})
			if err := store.Close(); err != nil {
				test.Fatal(err)
			}
			sealed := interruptRotation(test, directory, stage)
			remote := &memoryRemote{exists: true, object: syncremote.Object{Version: "v2", Data: sealed}}
			client, _ := pairedClient(test, remote)
			reopened, err := syncjournal.Open(directory, appliedProfile)
			if err != nil {
				test.Fatal(err)
			}
			defer reopened.Close()
			request := syncflow.AppliedRequest{Enabled: true, Journal: reopened}
			old, next := []byte(testPassphrase), []byte(rotatedPassphrase)
			if stage == "before" {
				previous, err := client.ReadApplied(test.Context(), old, request)
				if err != nil || !reflect.DeepEqual(previous, before) {
					test.Fatalf("替换前退出丢失原配对: %v", err)
				}
				if _, err := client.RotateRecorded(test.Context(), old, next, reopened); err != nil {
					test.Fatal(err)
				}
			}
			after, err := client.ReadApplied(test.Context(), next, request)
			if err != nil || !reflect.DeepEqual(after.Baseline, before.Baseline) || !bytes.Equal(after.Checkpoint, before.Checkpoint) {
				test.Fatalf("重启后新口令无法读取原配对: %v", err)
			}
			plan, err := client.PrepareRecorded(test.Context(), next, syncflow.RecordedRequest{
				Enabled: true, Local: after.Baseline.Snapshot, AppliedRevision: after.JournalRevision,
			}, reopened)
			if err != nil {
				test.Fatal(err)
			}
			defer plan.Discard()
			if remote.writes != 0 {
				test.Fatal("恢复期间重复上传远端文件")
			}
		})
	}
}
