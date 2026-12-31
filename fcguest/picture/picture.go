// Package picture makes a jpeg, png or webp smaller: fewer pixels, encoded
// again. The clients use it before they send a picture, the guest agent for the
// previews of the chat. The host never does: it decodes no image. The two are
// modules of their own, so the same files are in clients/mygo/picture and in
// fcguest/picture (TestPictureInSync there compares them).
//
// It uses pure Go decoders, works in small steps so that a page with one
// thread stays usable, and bounds the memory by the file's header before
// anything decodes.
package picture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"io"
)

// Options say how small.
type Options struct {
	Long  int // the longer side at most
	Short int // but the shorter side stays at least this, so a long page can be read
	// Box, when set, is what the upright picture has to fit instead.
	Box     image.Point
	Quality int   // of the jpeg
	Enough  int   // a file of at most so many bytes stays as it is
	Memory  int64 // decoded pixels at most, in bytes
	// Step is called again and again while it works, nil for never. An error
	// ends the work with it.
	Step func() error
	// WebP decodes that format, which the standard library cannot. Without it
	// a webp stays as it is.
	WebP *Decoder
}

// Decoder is one image format.
type Decoder struct {
	Config func(io.Reader) (image.Config, error)
	Decode func(io.Reader) (image.Image, error)
}

var (
	// ErrKeep means that the file should be used as it is: small already,
	// animated, or not smaller when made again.
	ErrKeep = errors.New("the picture stays as it is")
	// ErrTooLarge means that decoding would need more than Options.Memory.
	ErrTooLarge = errors.New("too many pixels to make it smaller")
	// ErrBroken means that the file does not decode.
	ErrBroken = errors.New("the picture is broken")
)

// Result is the smaller file, upright and without any metadata.
type Result struct {
	Data []byte
	Mime string // image/jpeg, or image/png for one with transparency
	W, H int
}

// Shrink makes data, a file of type mime with EXIF orientation orient (0 or 1
// for none), smaller. The result is always clearly smaller than data; when it
// would not be, the error is ErrKeep. It never panics.
func Shrink(data []byte, mime string, orient int, o Options) (res Result, err error) {
	if len(data) <= o.Enough || animated(data, mime) {
		return res, ErrKeep
	}
	var dec *Decoder
	switch mime {
	case "image/jpeg":
		dec = &Decoder{jpeg.DecodeConfig, jpeg.Decode}
	case "image/png":
		dec = &Decoder{png.DecodeConfig, png.Decode}
	case "image/webp":
		dec = o.WebP
	}
	if dec == nil {
		return res, ErrKeep
	}
	var stopped error
	step := func() error {
		if o.Step != nil && stopped == nil {
			stopped = o.Step()
		}
		return stopped
	}
	defer func() {
		if r := recover(); r != nil { // a decoder bug
			res, err = Result{}, ErrBroken
		}
		if stopped != nil {
			res, err = Result{}, stopped
		}
	}()
	cfg, err := dec.Config(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return res, ErrBroken
	}
	if int64(cfg.Width)*int64(cfg.Height) > o.Memory*2/pixelCost(data, mime) {
		return res, ErrTooLarge
	}
	src, err := dec.Decode(&stepReader{b: data, step: step})
	if err != nil {
		return res, ErrBroken
	}
	w, h := Fit(cfg.Width, cfg.Height, o.Long, o.Short)
	if o.Box != (image.Point{}) {
		box := o.Box
		if orient >= 5 && orient <= 8 { // it is turned after this
			box.X, box.Y = box.Y, box.X
		}
		w, h = FitBox(cfg.Width, cfg.Height, box)
	}
	small, err := scale(src, w, h, step)
	if err != nil {
		return res, err
	}
	src = nil
	small = upright(small, orient)
	out := &stepWriter{step: step, max: len(data) * 4 / 5}
	if small.Opaque() {
		res.Mime, err = "image/jpeg", jpeg.Encode(out, small, &jpeg.Options{Quality: o.Quality})
	} else {
		res.Mime, err = "image/png", png.Encode(out, small)
	}
	if err != nil {
		return Result{}, err
	}
	res.Data, res.W, res.H = out.b, small.Rect.Dx(), small.Rect.Dy()
	return res, nil
}

// Fit is the size of a w x h picture whose longer side is at most long, unless
// that makes the shorter side less than short. It never grows.
func Fit(w, h, long, short int) (int, int) {
	l, s := max(w, h), min(w, h)
	n, d := long, l // the scale n/d
	if s*long < short*l {
		n, d = short, s
	}
	if n >= d {
		return w, h
	}
	return max(1, (w*n+d/2)/d), max(1, (h*n+d/2)/d)
}

// FitBox is the size of a w x h picture inside box. It never grows.
func FitBox(w, h int, box image.Point) (int, int) {
	n, d := box.X, w
	if h*box.X > w*box.Y {
		n, d = box.Y, h
	}
	if n >= d {
		return w, h
	}
	return max(1, (w*n+d/2)/d), max(1, (h*n+d/2)/d)
}

// pixelCost is twice the bytes a pixel takes while data decodes.
func pixelCost(data []byte, mime string) int64 {
	switch mime {
	case "image/png":
		if len(data) > 24 && data[24] == 16 {
			return 16
		}
		return 8
	case "image/webp":
		return 8
	}
	// The planes, and for a progressive file four bytes per coefficient.
	for i := 2; i+4 <= len(data) && data[i] == 0xff; {
		m, n := data[i+1], int(binary.BigEndian.Uint16(data[i+2:]))
		if m == 0xff {
			i++
			continue
		}
		if m >= 0xc0 && m <= 0xc2 && i+10 <= len(data) {
			cost := int64(6) // three full planes
			if c := int(data[i+9]); c == 1 {
				cost = 2
			} else if c == 4 {
				cost = 8 + 8 // turned into CMYK on the way
			} else if i+12 <= len(data) && data[i+11] == 0x22 {
				cost = 3
			}
			if m == 0xc2 {
				cost *= 5
			}
			return cost
		}
		i += 2 + n
	}
	return 6 * 5
}

// animated says whether the file moves, or is a kind that may.
func animated(b []byte, mime string) bool {
	switch mime {
	case "image/gif":
		return true
	case "image/png": // acTL comes before the first IDAT
		for i := 8; i+8 <= len(b); {
			switch string(b[i+4 : i+8]) {
			case "acTL":
				return true
			case "IDAT":
				return false
			}
			n := int64(binary.BigEndian.Uint32(b[i:]))
			if n > int64(len(b)) {
				return false
			}
			i += 12 + int(n)
		}
	case "image/webp":
		return len(b) > 20 && string(b[12:16]) == "VP8X" && b[20]&0x02 != 0
	}
	return false
}

// scale averages every pixel of the result over the pixels it covers, with
// their share at its edges.
func scale(src image.Image, w, h int, step func() error) (*image.RGBA, error) {
	r := src.Bounds()
	sw, sh := r.Dx(), r.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	const rows = 16
	strip := image.NewRGBA(image.Rect(0, 0, sw, min(rows, sh)))
	if w == sw && h == sh {
		for y := 0; y < sh; y += rows {
			if err := step(); err != nil {
				return nil, err
			}
			draw.Draw(dst, image.Rect(0, y, w, min(y+rows, h)), src, r.Min.Add(image.Pt(0, y)), draw.Src)
		}
		return dst, nil
	}
	var (
		sum  = make([]float32, 4*w) // the row of dst being made
		line = make([]float32, 4*w) // a row of src, as wide as dst
		kx   = float32(w) / float32(sw)
		area = kx * float32(h) / float32(sh)
		dy   int
	)
	for y := 0; y < sh; y++ {
		if y%rows == 0 {
			if err := step(); err != nil {
				return nil, err
			}
			draw.Draw(strip, image.Rect(0, 0, sw, min(rows, sh-y)), src, r.Min.Add(image.Pt(0, y)), draw.Src)
		}
		clear(line)
		row := strip.Pix[y%rows*strip.Stride:]
		// Pixel x covers [x*w, (x+1)*w) and column d covers [d*sw, (d+1)*sw).
		d, end := 0, sw
		for x, at := 0, 0; x < sw; x, at = x+1, at+w {
			p := row[4*x : 4*x+4 : 4*x+4]
			q := line[4*d : 4*d+4 : 4*d+4]
			if at+w <= end {
				q[0] += float32(p[0])
				q[1] += float32(p[1])
				q[2] += float32(p[2])
				q[3] += float32(p[3])
				if at+w == end {
					d, end = d+1, end+sw
				}
				continue
			}
			f := float32(end-at) / float32(w)
			n := line[4*d+4 : 4*d+8 : 4*d+8]
			for k := range 4 {
				q[k] += float32(p[k]) * f
				n[k] += float32(p[k]) * (1 - f)
			}
			d, end = d+1, end+sw
		}
		at, end := y*h, (dy+1)*sh
		f := float32(1)
		if at+h > end {
			f = float32(end-at) / float32(h)
		}
		for i, v := range line {
			sum[i] += v * f
		}
		if at+h >= end {
			pix := dst.Pix[dy*dst.Stride:]
			for i, v := range sum {
				pix[i] = uint8(min(255, v*area+0.5))
				sum[i] = line[i] * (1 - f)
			}
			dy++
		}
	}
	return dst, nil
}

// upright turns m as the EXIF orientation o says it is to be seen.
func upright(m *image.RGBA, o int) *image.RGBA {
	if o < 2 || o > 8 {
		return m
	}
	w, h := m.Rect.Dx(), m.Rect.Dy()
	out := image.NewRGBA(image.Rect(0, 0, w, h))
	if o >= 5 {
		out = image.NewRGBA(image.Rect(0, 0, h, w))
	}
	for y := range h {
		for x := range w {
			tx, ty := x, y
			switch o {
			case 2:
				tx = w - 1 - x
			case 3:
				tx, ty = w-1-x, h-1-y
			case 4:
				ty = h - 1 - y
			case 5:
				tx, ty = y, x
			case 6:
				tx, ty = h-1-y, x
			case 7:
				tx, ty = h-1-y, w-1-x
			case 8:
				tx, ty = y, w-1-x
			}
			copy(out.Pix[ty*out.Stride+4*tx:][:4], m.Pix[y*m.Stride+4*x:][:4])
		}
	}
	return out
}

// stepReader hands out b in pieces and calls step before each.
type stepReader struct {
	b    []byte
	step func() error
}

func (r *stepReader) Read(p []byte) (int, error) {
	if len(r.b) == 0 {
		return 0, io.EOF
	}
	if err := r.step(); err != nil {
		return 0, err
	}
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}

// stepWriter collects what is written, up to max bytes.
type stepWriter struct {
	b    []byte
	max  int
	step func() error
}

func (w *stepWriter) Write(p []byte) (int, error) {
	if err := w.step(); err != nil {
		return 0, err
	}
	if len(w.b)+len(p) > w.max {
		return 0, ErrKeep
	}
	w.b = append(w.b, p...)
	return len(p), nil
}
