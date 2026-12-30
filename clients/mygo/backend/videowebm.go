package backend

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"
)

// Element ids, as Matroska names them.
const (
	idVoid     = 0xec
	idCRC      = 0xbf
	idSegment  = 0x18538067
	idSeekHead = 0x114d9b74
	idSeek     = 0x4dbb
	idSeekID   = 0x53ab
	idInfo     = 0x1549a966
	idTracks   = 0x1654ae6b
	idTrack    = 0xae
	idCues     = 0x1c53bb6b
	idCluster  = 0x1f43b675
	idTags     = 0x1254c367
	idAttach   = 0x1941a469
	idChapters = 0x1043a770
	idCodecID  = 0x86
	idPrivate  = 0x63a2
	idTrackNo  = 0xd7
	idTrackUID = 0x73c5
	idKind     = 0x83
	idDocType  = 0x4282
)

// What becomes of an element. A master is cleaned by its own rules; an
// element that has no rule refuses the file.
type webmRule struct {
	do byte // 'n' a number stays, 'b' text goes blank, 'd' goes, 'x' the caller looks
	in webmRules
}

type webmRules map[uint32]webmRule

func rules(numbers, drop []uint32, more webmRules) webmRules {
	r := webmRules{idVoid: {do: 'd'}, idCRC: {do: 'd'}}
	for _, id := range numbers {
		r[id] = webmRule{do: 'n'}
	}
	for _, id := range drop {
		r[id] = webmRule{do: 'd'}
	}
	for id, m := range more {
		r[id] = m
	}
	return r
}

type ids = []uint32

var (
	webmHead = rules(ids{0x4286, 0x42f7, 0x42f2, 0x42f3, 0x4287, 0x4285}, ids{0x4281}, webmRules{idDocType: {do: 'x'}})
	webmInfo = rules(ids{0x2ad7b1, 0x4489}, // scale, duration
		// title, date, ids and names of this and other files, chapters
		ids{0x7ba9, 0x4461, 0x73a4, 0x7384, 0x3cb923, 0x3c83ab, 0x3eb923, 0x3e83bb, 0x4444, 0x6924},
		webmRules{0x4d80: {do: 'b'}, 0x5741: {do: 'b'}}) // muxer, writer
	webmCues = rules(nil, nil, webmRules{0xbb: {in: rules(ids{0xb3}, nil, webmRules{
		0xb7: {in: rules(ids{0xf7, 0xf1, 0xf0, 0xb2, 0x5378, 0xea}, ids{0xdb}, nil)}})}})
	webmTrack = rules(
		ids{idTrackNo, idKind, 0xb9, 0x88, 0x55aa, 0x9c, 0x6de7, 0x6df8, 0x23e383, 0x234e7a, 0x23314f, 0x56aa, 0x56bb},
		// name, codec's name, settings and links, languages, flags, additions
		ids{0x536e, 0x258688, 0x3a9697, 0x3b4040, 0x26b240, 0x7446, 0x22b59c, 0x22b59d, 0x6fab, 0x6624, 0xaa,
			0x55ab, 0x55ac, 0x55ad, 0x55ae, 0x55af, 0x55ee, 0x41e4},
		webmRules{idCodecID: {do: 'x'}, idPrivate: {do: 'x'}, idTrackUID: {do: 'x'},
			0xe0: {in: rules(ids{0xb0, 0xba, 0x54b0, 0x54ba, 0x54b2, 0x54b3, 0x9a, 0x9d, 0x53b8, 0x54aa, 0x54bb, 0x54cc, 0x54dd, 0x2383e3},
				ids{0x53c0, 0x7670, 0x2eb524, 0x2fb523}, // alpha, projection
				webmRules{0x55b0: {in: rules(ids{0x55b1, 0x55b2, 0x55b3, 0x55b4, 0x55b5, 0x55b6, 0x55b7, 0x55b8, 0x55b9, 0x55ba, 0x55bb, 0x55bc, 0x55bd}, nil,
					webmRules{0x55d0: {in: rules(ids{0x55d1, 0x55d2, 0x55d3, 0x55d4, 0x55d5, 0x55d6, 0x55d7, 0x55d8, 0x55d9, 0x55da}, nil, nil)}})}})},
			0xe1: {in: rules(ids{0xb5, 0x78b5, 0x9f, 0x6264}, ids{0x7d7b, 0x52f1}, nil)}})
	// time, position, size of the one before; the blocks are 'x'
	webmCluster = rules(ids{0xe7, 0xa7, 0xab}, ids{0x5854}, webmRules{0xa3: {do: 'x'}, 0xa0: {do: 'x'}})
	webmGroup   = rules(ids{0x9b, 0xfb, 0xfa, 0x75a2}, ids{0x75a1, 0xa2, 0xa4, 0x8e}, webmRules{0xa1: {do: 'x'}})
)

func unknownElement(in string, id uint32) error {
	return fmt.Errorf("unknown element %#x in %s", id, in)
}

// webmHeader reads an element's id and size (-1 when it is left open) and
// how long the two are.
func webmHeader(b []byte) (id uint32, size int64, n int, err error) {
	if len(b) < 2 || b[0] < 0x10 {
		return 0, 0, 0, errCut
	}
	n = bits.LeadingZeros8(b[0]) + 1
	if len(b) <= n || b[n] == 0 {
		return 0, 0, 0, errCut
	}
	for _, c := range b[:n] {
		id = id<<8 | uint32(c)
	}
	w := bits.LeadingZeros8(b[n]) + 1
	if len(b) < n+w {
		return 0, 0, 0, errCut
	}
	v := uint64(b[n]) & (0xff >> w)
	for _, c := range b[n+1 : n+w] {
		v = v<<8 | uint64(c)
	}
	if v == 1<<(7*w)-1 {
		return id, -1, n + w, nil
	}
	return id, int64(v), n + w, nil
}

// voidHead starts an element of n bytes in all (2 or more) that says nothing;
// zeros follow.
func voidHead(n int64) []byte {
	if n < 9 {
		return []byte{idVoid, 0x80 | byte(n-2)}
	}
	h := binary.BigEndian.AppendUint64([]byte{idVoid}, uint64(n-9))
	h[1] = 1
	return h
}

func dropElement(el []byte) {
	clear(el)
	copy(el, voidHead(int64(len(el))))
}

// elements calls f with every element of b, whole and its payload, to be
// changed in place.
func elements(b []byte, f func(id uint32, el, p []byte) error) error {
	for len(b) > 0 {
		id, size, h, err := webmHeader(b)
		if err != nil {
			return err
		}
		if size < 0 || size > int64(len(b)-h) {
			return errCut
		}
		n := h + int(size)
		if err := f(id, b[:n:n], b[h:n:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// clean applies r to the elements in b.
func (r webmRules) clean(b []byte, in string, x func(id uint32, el, p []byte) error) error {
	return elements(b, func(id uint32, el, p []byte) error {
		m, ok := r[id]
		switch {
		case !ok:
			return unknownElement(in, id)
		case m.in != nil:
			return m.in.clean(p, in, x)
		case m.do == 'x':
			return x(id, el, p)
		case m.do == 'b':
			clear(p)
		case m.do == 'd':
			dropElement(el)
		case len(p) > 8:
			return fmt.Errorf("a broken element %#x in %s", id, in)
		}
		return nil
	})
}

func (s *scrub) webm() error {
	b, err := s.bytes(0, min(12, s.size))
	if err != nil {
		return err
	}
	_, size, h, err := webmHeader(b)
	if err != nil || size < 0 {
		return errCut
	}
	at := int64(h) + size
	doc := ""
	err = s.master(0, int64(h), size, func(b []byte) error {
		return webmHead.clean(b, "the file header", func(_ uint32, _, p []byte) error {
			doc = string(bytes.TrimRight(p, "\x00"))
			return nil
		})
	})
	if err != nil {
		return err
	}
	if doc != "webm" {
		return errors.New("a Matroska file, not a webm")
	}
	segment := false
	for at < s.size {
		id, size, h, err := s.element(at, s.size)
		if err != nil {
			return err
		}
		switch {
		case id == idSegment && !segment:
			segment = true
			if size < 0 {
				size = s.size - at - h
			}
			if err := s.segment(at+h, at+h+size); err != nil {
				return err
			}
		case id == idVoid && size >= 0:
			s.void(at, h+size)
		default:
			return unknownElement("the file", id)
		}
		at += h + size
	}
	if !segment {
		return errCut
	}
	return nil
}

// element reads the header at at of an element that ends by end.
func (s *scrub) element(at, end int64) (id uint32, size, h int64, err error) {
	b, err := s.bytes(at, min(12, end-at))
	if err != nil {
		return 0, 0, 0, err
	}
	id, size, n, err := webmHeader(b)
	if err == nil && size > end-at-int64(n) {
		err = errCut
	}
	return id, size, int64(n), err
}

func (s *scrub) void(at, n int64) {
	h := voidHead(n)
	s.put(at, h)
	s.zero(at+int64(len(h)), n-int64(len(h)))
}

// master cleans an element small enough for memory.
func (s *scrub) master(at, h, size int64, f func(b []byte) error) error {
	if size < 0 {
		return errors.New("an index without a length")
	}
	b, err := s.bytes(at+h, size)
	if err != nil {
		return err
	}
	b = slices.Clone(b)
	if err := f(b); err != nil {
		return err
	}
	s.put(at+h, b)
	return nil
}

func (s *scrub) segment(at, end int64) error {
	var tracks map[uint64]videoCodec
	for at < end {
		id, size, h, err := s.element(at, end)
		if err != nil {
			return err
		}
		switch id {
		case idSeekHead:
			err = s.master(at, h, size, cleanSeek)
		case idInfo:
			err = s.master(at, h, size, func(b []byte) error {
				_ = elements(b, func(id uint32, _, _ []byte) error {
					s.personal = s.personal || id == 0x7ba9 // the title, free text
					return nil
				})
				return webmInfo.clean(b, "the file information", nil)
			})
		case idCues:
			err = s.master(at, h, size, func(b []byte) error { return webmCues.clean(b, "the index", nil) })
		case idTracks:
			if tracks != nil {
				return errors.New("a second list of tracks")
			}
			tracks = map[uint64]videoCodec{}
			err = s.master(at, h, size, func(b []byte) error { return s.webmTracks(b, tracks) })
		case idCluster:
			if tracks == nil {
				return errors.New("pictures before the list of tracks")
			}
			to := end
			if size >= 0 {
				to = at + h + size
			}
			at, err = s.cluster(at+h, to, size < 0, tracks)
			if err != nil {
				return err
			}
			continue
		case idTags, idAttach, idChapters, idVoid, idCRC:
			if size < 0 {
				return errCut
			}
			s.personal = s.personal || id == idTags || id == idAttach || id == idChapters
			s.void(at, h+size)
		default:
			return unknownElement("the file", id)
		}
		if err != nil {
			return err
		}
		at += h + size
	}
	if tracks == nil {
		return errors.New("no list of tracks in it")
	}
	return nil
}

// cleanSeek drops the pointers to what is dropped.
func cleanSeek(b []byte) error {
	return elements(b, func(id uint32, el, p []byte) error {
		if id == idVoid || id == idCRC {
			dropElement(el)
			return nil
		}
		if id != idSeek {
			return unknownElement("the seek list", id)
		}
		keep := false
		err := elements(p, func(id uint32, el, p []byte) error {
			switch {
			case id == idSeekID && len(p) == 4:
				switch binary.BigEndian.Uint32(p) {
				case idSeekHead, idInfo, idTracks, idCues, idCluster:
					keep = true
				}
			case id == 0x53ac && len(p) <= 8: // position
			case id == idVoid || id == idCRC:
				dropElement(el)
			default:
				return unknownElement("the seek list", id)
			}
			return nil
		})
		if err == nil && !keep {
			dropElement(el)
		}
		return err
	})
}

func webmNumber(p []byte) (v uint64) {
	for _, c := range p {
		v = v<<8 | uint64(c)
	}
	return v
}

func (s *scrub) webmTracks(b []byte, tracks map[uint64]videoCodec) error {
	var had, left [2]bool // pictures, sound
	err := elements(b, func(id uint32, el, p []byte) error {
		if id == idVoid || id == idCRC {
			dropElement(el)
			return nil
		}
		if id != idTrack {
			return unknownElement("the list of tracks", id)
		}
		var no, kind uint64
		var codec string
		var private []byte
		seen := map[uint32]bool{}
		err := elements(p, func(id uint32, _, p []byte) error {
			if seen[id] && (id == idTrackNo || id == idKind || id == idCodecID || id == idPrivate) {
				return errors.New("a track that says the same thing twice") // only the last would be looked at
			}
			seen[id] = true
			switch id {
			case idTrackNo:
				no = webmNumber(p)
			case idKind:
				kind = webmNumber(p)
			case idCodecID:
				codec = string(bytes.TrimRight(p, "\x00"))
			case idPrivate:
				private = p
			case 0x6d80:
				return errors.New("an encrypted or compressed track")
			case 0xe2:
				return errors.New("a track made of others")
			}
			return nil
		})
		if err != nil {
			return err
		}
		if _, twice := tracks[no]; no == 0 || twice {
			return errors.New("a broken list of tracks")
		}
		if kind == 1 || kind == 2 {
			had[kind-1] = true
		}
		var c videoCodec
		keepPrivate := true
		switch {
		case kind == 1 && codec == "V_VP8":
			keepPrivate = false
		case kind == 1 && codec == "V_VP9":
			keepPrivate = len(private) <= 12
		case kind == 1 && codec == "V_AV1":
			c, err = cleanAV1C(private)
		case kind == 1 && codec == "V_MPEG4/ISO/AVC": // browsers record this, too
			c, err = cleanAVCC(private)
		case kind == 2 && codec == "A_OPUS":
			if n := len(private); n < 19 || private[18] == 0 && n != 19 || private[18] != 0 && n != 21+int(private[9]) {
				err = errConfig
			}
		case kind == 2 && codec == "A_VORBIS":
			err = cleanVorbis(private)
		default:
			s.personal = true
			dropElement(el)
			return nil
		}
		if err != nil {
			return err
		}
		tracks[no], left[kind-1] = c, true
		return webmTrack.clean(p, "a track", func(id uint32, el, p []byte) error {
			switch {
			case id == idTrackUID && len(p) > 0: // only has to differ from the others'
				clear(p)
				p[len(p)-1] = byte(no)
			case id == idPrivate && !keepPrivate:
				dropElement(el)
			}
			return nil
		})
	})
	switch {
	case err != nil:
		return err
	case had[0] && !left[0]:
		return errors.New("its picture codec is not known here")
	case !left[0]:
		return errors.New("no pictures in it")
	case had[1] && !left[1]:
		return errors.New("its sound codec is not known here")
	}
	return nil
}

// cleanVorbis empties the comments, the second of the three packets that
// start the sound.
func cleanVorbis(b []byte) error {
	if len(b) < 3 || b[0] != 2 {
		return errConfig
	}
	var n [2]int
	i := 1
	for k := range n {
		for {
			if i >= len(b) {
				return errConfig
			}
			c := b[i]
			i++
			n[k] += int(c)
			if c != 255 {
				break
			}
		}
	}
	if n[0] != 30 || n[1] < 16 || n[0]+n[1] > len(b)-i {
		return errConfig
	}
	p := b[i+n[0]:][:n[1]]
	if string(p[:7]) != "\x03vorbis" {
		return errConfig
	}
	// The maker's name fills the room with blanks, no comments, the end bit.
	binary.LittleEndian.PutUint32(p[7:], uint32(len(p)-16))
	copy(p[11:], bytes.Repeat([]byte{' '}, len(p)-16))
	clear(p[len(p)-5:])
	p[len(p)-1] = 1
	return nil
}

// cluster cleans the blocks from at on and says where it ends. An open one
// ends where the next element of the segment starts.
func (s *scrub) cluster(at, end int64, open bool, tracks map[uint64]videoCodec) (int64, error) {
	for at < end {
		id, size, h, err := s.element(at, end)
		if err != nil {
			return 0, err
		}
		if open {
			switch id {
			case idCluster, idCues, idTags, idInfo, idSeekHead, idTracks, idAttach, idChapters:
				return at, nil
			}
		}
		if err := s.clusterElement(webmCluster, id, at, h, size, tracks); err != nil {
			return 0, err
		}
		at += h + size
	}
	return at, nil
}

func (s *scrub) clusterElement(r webmRules, id uint32, at, h, size int64, tracks map[uint64]videoCodec) error {
	m, ok := r[id]
	switch {
	case !ok:
		return unknownElement("the pictures", id)
	case size < 0:
		return errCut
	case m.do == 'd':
		s.void(at, h+size)
	case m.do == 'n' && size > 8:
		return fmt.Errorf("a broken element %#x in the pictures", id)
	case id == 0xa3:
		keep, err := s.block(at+h, size, tracks)
		if err == nil && !keep {
			s.void(at, h+size)
		}
		return err
	case id == 0xa0:
		// Whether the group stays shows only at its block.
		mark, keep, blocks := len(s.patches), false, 0
		for i, end := at+h, at+h+size; i < end; {
			id, size, h, err := s.element(i, end)
			if err != nil {
				return err
			}
			if id == 0xa1 {
				blocks++
				keep, err = s.block(i+h, size, tracks)
			} else {
				err = s.clusterElement(webmGroup, id, i, h, size, tracks)
			}
			if err != nil {
				return err
			}
			i += h + size
		}
		if blocks != 1 {
			return errors.New("a broken group of pictures")
		}
		if !keep {
			s.patches = s.patches[:mark]
			s.void(at, h+size)
		}
	}
	return nil
}

// block walks one block; keep is false when its track goes.
func (s *scrub) block(at, n int64, tracks map[uint64]videoCodec) (keep bool, err error) {
	if n < 0 {
		return false, errCut
	}
	b, err := s.bytes(at, min(n, 12))
	if err != nil {
		return false, err
	}
	if len(b) == 0 || b[0] == 0 {
		return false, errCut
	}
	w := bits.LeadingZeros8(b[0]) + 1
	if len(b) < w+3 {
		return false, errCut
	}
	no := uint64(b[0]) & (0xff >> w)
	for _, c := range b[1:w] {
		no = no<<8 | uint64(c)
	}
	c, keep := tracks[no]
	if !keep || c.kind == 0 {
		return keep, nil
	}
	if b[w+2]&6 != 0 {
		return false, errors.New("several pictures in one block")
	}
	return true, s.sample(c, at+int64(w)+3, n-int64(w)-3)
}
