//go:build !darwin

package scan

import (
	"context"
	"errors"
)

func scanProcessMemory(ctx context.Context, pid int, chunkSize int, maxBytes int64, onChunk func([]byte) bool) (int, int64, error) {
	return 0, 0, errors.New("scan: WeChat memory key scanning is only supported on macOS")
}

func openProcessMemory(ctx context.Context, pid int) (memoryRegionReader, error) {
	return nil, errors.New("scan: WeChat memory key scanning is only supported on macOS")
}
