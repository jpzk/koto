package backend

import (
	"golang.org/x/image/webp"

	"koto/clients/mygo/picture"
)

// How small a picture is made before it is sent (docs/DESIGN.md, "Attach a
// picture"). Claude looks at 1568 or 2576 pixels on the longer side at most,
// OpenAI at 2048.
var (
	smallPhoto = picture.Options{Long: 2048, Short: 1080, Quality: 82, Enough: 300 << 10, Memory: 200 << 20}
	// Screenshots are png or webp: text wants more pixels and a finer jpeg.
	smallShot = picture.Options{Long: 2576, Short: 1080, Quality: 88, Enough: 300 << 10, Memory: 200 << 20}
)

// CanShrink says whether Smaller may find something to do. It is quick.
func (i Image) CanShrink() bool {
	return i.mime != "image/gif" && len(i.data) > smallPhoto.Enough
}

// Smaller is i with fewer pixels and bytes, upright, and its size. The error
// is picture.ErrKeep when i should go as it is. step is called often, for a
// page with one thread to do something else, and to end the work with an error.
func (i Image) Smaller(step func() error) (small Image, w, h int, err error) {
	o := smallPhoto
	if i.mime != "image/jpeg" {
		o = smallShot
	}
	o.Step, o.WebP = step, &picture.Decoder{Config: webp.DecodeConfig, Decode: webp.Decode}
	r, err := picture.Shrink(i.data, i.mime, picture.Orientation(i.data, i.mime), o)
	if err != nil {
		return Image{}, 0, 0, err
	}
	// The encoders write no metadata. The one way into an Image checks it.
	small, err = NewImage(r.Data, r.Mime)
	if err != nil {
		return Image{}, 0, 0, err
	}
	small.personal = i.personal
	return small, r.W, r.H, nil
}
