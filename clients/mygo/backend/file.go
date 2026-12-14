package backend

import (
	"context"
	"errors"
)

// MaxFile is the largest file GET /file serves (contract: <= 10 MiB).
const MaxFile = 10 << 20

// ErrFileUnavailable means the bridge cannot read guest files: GET /file
// answers 501 (a bridge without the daemon ReadFile RPC).
var ErrFileUnavailable = errors.New("file viewer not available yet")

// ErrFileNotFound means the file does not exist in the guest /workspace
// (GET /file 404, the RPC's NotFound).
var ErrFileNotFound = errors.New("file not found")

// File is a guest /workspace file as GET /file returns it.
type File struct {
	Data []byte
	Mime string // image/png|jpeg|gif|webp, text/plain or text/markdown
}

// FileReader is implemented by backends that can read guest files. It is
// apart from Backend so the contract's interface stays as agreed.
type FileReader interface {
	ReadFile(ctx context.Context, group, path string) (File, error)
}
