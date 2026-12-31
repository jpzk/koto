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

// PreviewReader is implemented by backends that can ask for a small copy of a
// large picture. The guest makes it (fcguest/preview.go). Where the bridge, the
// daemon or the guest is too old for that, and for a file that is small already,
// the file itself comes, by the same rules as from ReadFile.
type PreviewReader interface {
	ReadPreview(ctx context.Context, group, path string) (File, error)
}

// Why the bridge refused a file, for the ones a client words itself.
var (
	ErrVMStopped    = errors.New("the group's VM is not running") // 503
	ErrFileTooLarge = errors.New("file larger than 10 MiB")       // 413
	ErrFileType     = errors.New("file type not viewable")        // 415
	ErrFilePixels   = errors.New("image has too many pixels")     // 422
)
