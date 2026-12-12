package settings

import (
	"context"
	"io"
	"os"
)

// readBackupFile 在解析前限制读取量；Stat 快速拒绝大文件，LimitReader 防止读取期间增长。
func readBackupFile(ctx context.Context, path string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	closed := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		file.Close()
		close(closed)
	})
	defer func() {
		if !stop() {
			<-closed
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > backupMaxFileBytes {
		return nil, ErrBackupFormat
	}
	return readBackupData(ctx, file)
}

func readBackupData(ctx context.Context, reader io.Reader) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(reader, backupMaxFileBytes+1))
	if cancelErr := ctx.Err(); cancelErr != nil {
		return nil, cancelErr
	}
	if err != nil {
		return nil, err
	}
	if len(data) > backupMaxFileBytes {
		return nil, ErrBackupFormat
	}
	return data, nil
}
