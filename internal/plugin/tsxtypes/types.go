// Package tsxtypes writes the TypeScript declarations a plugin project's
// editor uses for nsgo and nsgo/ui.
package tsxtypes

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/nsgo/tsx"
	_ "github.com/nsgo-dev/nsgo/tsx/ui"
)

// TSConfig is the project-level config that extends NSGo's generated one.
const TSConfig = `{
  "extends": "./.nsgo/tsconfig.json",
  "include": ["**/*.ts", "**/*.tsx"]
}
`

// Sync writes .nsgo/types and .nsgo/tsconfig.json, and creates the project
// tsconfig.json when absent. It returns whether the project config was created.
func Sync(directory string) (created bool, err error) {
	root, err := cleanProjectDir(directory)
	if err != nil {
		return false, err
	}
	if err := tsx.WriteDeclarations(filepath.Join(root, ".nsgo")); err != nil {
		return false, fmt.Errorf("write types: %w", err)
	}

	config := filepath.Join(root, "tsconfig.json")
	file, err := os.OpenFile(config, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("create tsconfig.json: %w", err)
	}

	written, writeErr := io.WriteString(file, TSConfig)
	if writeErr == nil && written != len(TSConfig) {
		writeErr = io.ErrShortWrite
	}
	syncErr := file.Sync()
	closeErr := file.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		return true, fmt.Errorf("write tsconfig.json: %w", err)
	}

	return true, nil
}

// cleanProjectDir 校验并返回现有项目目录的绝对路径。
func cleanProjectDir(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", errors.New("project directory is empty")
	}
	abs, err := filepath.Abs(filepath.Clean(directory))
	if err != nil {
		return "", fmt.Errorf("invalid project directory %q: %w", directory, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("invalid project directory %q: %w", directory, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("invalid project directory %q: not a directory", directory)
	}

	return abs, nil
}
