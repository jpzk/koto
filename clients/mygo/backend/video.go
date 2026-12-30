package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
)

// VideoMax is the largest video Send takes. koto-web, the daemon and the
// guest check the same number again.
const VideoMax = 100 << 20

const (
	videoIndexMax = 16 << 20 // an index, or one piece of metadata, held in memory
	videoWindow   = 1 << 20  // read at once while walking the pictures
)

// Video is an optional attachment of Send, without the location and device
// data of the file it came from. As with Image its fields are private:
// NewVideo is the only way to make one.
type Video struct {
	src      io.ReaderAt
	parts    []VideoPart
	size     int64
	mime     string
	personal bool
}

// VideoPart is a piece of a cleaned video: Data, or without Data Len bytes
// of the picked file from Off, or Len zeros when Off is negative.
type VideoPart struct {
	Data []byte
	Off  int64
	Len  int64
}

// Parts is the cleaned video in order. Don't change it.
func (v Video) Parts() []VideoPart { return v.parts }

// Size is the length of the cleaned video, the same as of the picked one.
func (v Video) Size() int64 { return v.size }

// Mime is video/mp4 (also for a QuickTime file) or video/webm.
func (v Video) Mime() string { return v.mime }

// PersonalRemoved says that the original held blocks or tracks of the kind
// that carries place and device.
func (v Video) PersonalRemoved() bool { return v.personal }

// Reader reads the cleaned video.
func (v Video) Reader() io.Reader {
	rs := make([]io.Reader, len(v.parts))
	for i, p := range v.parts {
		switch {
		case p.Data != nil:
			rs[i] = bytes.NewReader(p.Data)
		case p.Off < 0:
			rs[i] = io.LimitReader(zeros{}, p.Len)
		default:
			rs[i] = io.NewSectionReader(v.src, p.Off, p.Len)
		}
	}
	return io.MultiReader(rs...)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// NewVideo removes location and device data from an mp4, mov or webm file by
// overwriting it, so nothing moves and the file keeps its length. Every box
// or element is one that playing needs, one known to be droppable, or a
// reason to refuse the file. src is read in windows and stays in use: the
// result points into it.
func NewVideo(src io.ReaderAt, size int64) (Video, error) {
	if size > VideoMax {
		return Video{}, fmt.Errorf("not sent: the video is larger than %d MiB", VideoMax>>20)
	}
	s := &scrub{src: src, size: size}
	head, err := s.bytes(0, min(size, 12))
	if err != nil {
		return Video{}, fmt.Errorf("not sent: %w", err)
	}
	v := Video{src: src, size: size}
	switch {
	case len(head) == 12 && string(head[4:8]) == "ftyp":
		v.mime, err = "video/mp4", s.mp4()
	case bytes.HasPrefix(head, []byte{0x1a, 0x45, 0xdf, 0xa3}):
		v.mime, err = "video/webm", s.webm()
	default:
		return Video{}, errors.New("not sent: not an mp4, mov or webm video")
	}
	if err == nil {
		v.parts, err = s.parts()
	}
	if err != nil {
		return Video{}, fmt.Errorf("not sent: its location and device data cannot be removed safely (%w)", err)
	}
	v.personal = s.personal
	return v, nil
}

// scrub collects what to overwrite in a file.
type scrub struct {
	src      io.ReaderAt
	size     int64
	win      []byte
	winOff   int64
	patches  []patch
	personal bool
}

// patch overwrites n bytes at at, with data or with zeros.
type patch struct {
	at, n int64
	data  []byte
}

func (s *scrub) put(at int64, data []byte) {
	if len(data) > 0 {
		s.patches = append(s.patches, patch{at, int64(len(data)), data})
	}
}

func (s *scrub) zero(at, n int64) {
	if n > 0 {
		s.patches = append(s.patches, patch{at: at, n: n})
	}
}

// bytes is a piece of the source, good until the next call.
func (s *scrub) bytes(off, n int64) ([]byte, error) {
	if off < 0 || n < 0 || off > s.size || n > s.size-off {
		return nil, errCut
	}
	if n > videoIndexMax {
		return nil, errors.New("a piece of metadata is too large")
	}
	if off < s.winOff || off+n > s.winOff+int64(len(s.win)) {
		want := min(max(n, videoWindow), s.size-off)
		if int64(cap(s.win)) < want {
			s.win = make([]byte, want)
		}
		s.win, s.winOff = s.win[:want], off
		if got, err := s.src.ReadAt(s.win, off); int64(got) < want {
			s.win = s.win[:0]
			if err == nil || err == io.EOF {
				err = errCut
			}
			return nil, err
		}
	}
	return s.win[off-s.winOff:][:n:n], nil
}

// parts puts the patches between what stays of the source.
func (s *scrub) parts() ([]VideoPart, error) {
	slices.SortFunc(s.patches, func(a, b patch) int { return int(a.at - b.at) })
	var out []VideoPart
	at := int64(0)
	for _, p := range s.patches {
		if p.at < at || p.at+p.n > s.size {
			return nil, errors.New("its parts overlap")
		}
		if p.at > at {
			out = append(out, VideoPart{Off: at, Len: p.at - at})
		}
		at = p.at + p.n
		switch {
		case p.data != nil:
			out = append(out, VideoPart{Data: p.data, Len: p.n})
		case len(out) > 0 && out[len(out)-1].Data == nil && out[len(out)-1].Off < 0:
			out[len(out)-1].Len += p.n
		default:
			out = append(out, VideoPart{Off: -1, Len: p.n})
		}
	}
	if at < s.size {
		out = append(out, VideoPart{Off: at, Len: s.size - at})
	}
	return out, nil
}

// inPlace runs f over b as if it were a file and overwrites b.
func inPlace(b []byte, f func(s *scrub) error) error {
	s := &scrub{src: bytes.NewReader(b), size: int64(len(b))}
	if err := f(s); err != nil {
		return err
	}
	for _, p := range s.patches {
		if p.data != nil {
			copy(b[p.at:], p.data)
		} else {
			clear(b[p.at : p.at+p.n])
		}
	}
	return nil
}

// Source is the picked file that Parts points into.
func (v Video) Source() io.ReaderAt { return v.src }

// VideoSender is a Backend that takes a prompt with a video.
type VideoSender interface {
	// SendVideo sends text with v and returns once koto has all of it. An
	// error, or an end of ctx before that, means that nothing was sent,
	// unless the error says otherwise. sent hears how many bytes have gone,
	// from any goroutine and in any order.
	SendVideo(ctx context.Context, group, session, text string, v Video, sent func(int64)) error
}
