package shell

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // DecodeConfig for image/gif
	_ "image/jpeg" // DecodeConfig for image/jpeg
	_ "image/png"  // DecodeConfig for image/png

	_ "golang.org/x/image/webp" // DecodeConfig for image/webp

	"koto/clients/mygo/backend"
)

// MaxImageBytes caps an image sent or viewed: 10 MiB, as the bridge does.
const MaxImageBytes = backend.MaxFile

// MaxImageDim caps either side of an image, so a small file cannot
// decode into gigabytes of pixels.
const MaxImageDim = 16384

// ImageMimes are the image types the client sends and shows, with the
// format name image.DecodeConfig reports for each.
var ImageMimes = map[string]string{
	"image/png":  "png",
	"image/jpeg": "jpeg",
	"image/gif":  "gif",
	"image/webp": "webp",
}

// CheckImage vets image bytes before anything decodes them: the size
// cap, the mime allow-list, and the header's dimensions (DecodeConfig
// reads only the header), which must be within MaxImageDim and match
// the claimed type.
func CheckImage(data []byte, mime string) (w, h int, err error) {
	format, ok := ImageMimes[mime]
	if !ok {
		return 0, 0, fmt.Errorf("%q is not an allowed image type (png, jpeg, gif, webp)", mime)
	}
	if len(data) > MaxImageBytes {
		return 0, 0, fmt.Errorf("image is %d bytes, over the 10 MiB cap", len(data))
	}
	if len(data) == 0 {
		return 0, 0, errors.New("image is empty")
	}
	cfg, got, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0, 0, fmt.Errorf("not a readable %s: %v", format, err)
	}
	if got != format {
		return 0, 0, fmt.Errorf("file is %s, not %s", got, format)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > MaxImageDim || cfg.Height > MaxImageDim {
		return 0, 0, fmt.Errorf("image is %dx%d, over %dx%d", cfg.Width, cfg.Height, MaxImageDim, MaxImageDim)
	}
	return cfg.Width, cfg.Height, nil
}
