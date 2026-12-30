package backend

import (
	"bytes"
	"encoding/binary"
	"errors"
)

// What the coded pictures carry besides pictures: SEI messages of H.264 and
// H.265 and metadata units of AV1. Some cameras write their place there.

// videoCodec is how to walk the samples of a kept track.
type videoCodec struct {
	kind    byte // 'a' H.264, 'h' H.265, '1' AV1, 0 nothing to walk
	lenSize int  // bytes of a NAL unit's length
}

func (s *scrub) sample(c videoCodec, off, n int64) error {
	switch c.kind {
	case 'a', 'h':
		return s.nals(off, n, c.lenSize, c.kind == 'h')
	case '1':
		return s.obus(off, n)
	}
	return nil
}

func (s *scrub) nals(off, n int64, lenSize int, hevc bool) error {
	slice := false
	for n > 0 {
		b, err := s.bytes(off, int64(lenSize))
		if err != nil || int64(lenSize) > n {
			return errCut
		}
		l := int64(0)
		for _, c := range b {
			l = l<<8 | int64(c)
		}
		off, n = off+int64(lenSize), n-int64(lenSize)
		if l > n {
			return errCut
		}
		if l > 0 {
			if slice, err = s.nal(off, l, hevc, slice); err != nil {
				return err
			}
		}
		off, n = off+l, n-l
	}
	return nil
}

// nal cleans one NAL unit. slice says that picture data came before it in
// the sample, the answer that it did or that this is some.
func (s *scrub) nal(off, l int64, hevc, slice bool) (bool, error) {
	b, err := s.bytes(off, 1)
	if err != nil {
		return slice, err
	}
	var sei, keep, pic bool
	h := int64(1)
	if hevc {
		h = 2
		t := b[0] >> 1 & 0x3f
		sei = t == 39 || t == 40
		pic = t <= 9 || t >= 16 && t <= 21
		keep = pic || t >= 32 && t <= 34 || t >= 35 && t <= 37 && l <= 3
	} else {
		t := b[0] & 0x1f
		sei = t == 6
		pic = t >= 1 && t <= 5 || t == 19 || t == 20
		keep = pic || t == 7 || t == 8 || t >= 13 && t <= 15 || t >= 9 && t <= 11 && l <= 2
	}
	switch {
	case sei:
		b, err := s.bytes(off, l)
		if err != nil {
			return slice, err
		}
		if out := cleanSEI(b, int(h)); !bytes.Equal(out, b) {
			s.put(off, out)
		}
	case !keep:
		if l > videoIndexMax {
			return slice, errors.New("a piece of metadata is too large")
		}
		s.put(off, fillNAL(int(l), hevc, slice))
	}
	return slice || pic, nil
}

// fillNAL is a NAL unit of l bytes that says nothing: an SEI message of
// filler before the picture, where filler units are not allowed, else a
// filler unit.
func fillNAL(l int, hevc, slice bool) []byte {
	head, sei := []byte{12}, []byte{6}
	if hevc {
		head, sei = []byte{38 << 1, 1}, []byte{39 << 1, 1}
	}
	out := bytes.Repeat([]byte{0xff}, l)
	if !slice && l >= len(sei)+3 {
		copy(out, append(sei, fillSEI(l-len(sei)-1)...))
	} else {
		copy(out, head)
	}
	if l > len(head) {
		out[l-1] = 0x80
	}
	return out
}

// fillSEI is n bytes (2 or more) of filler messages, type 3.
func fillSEI(n int) []byte {
	var out []byte
	if (n-2)%256 == 255 { // no single message has this length
		out, n = []byte{3, 0}, n-2
	}
	k, r := (n-2)/256, (n-2)%256
	out = append(out, 3)
	out = append(out, bytes.Repeat([]byte{0xff}, k)...)
	out = append(out, byte(r))
	return append(out, bytes.Repeat([]byte{0xff}, 255*k+r)...)
}

// cleanSEI keeps the messages that say how to show the picture and turns the
// rest into filler. h is the length of the unit's header.
func cleanSEI(b []byte, h int) []byte {
	if len(b) < h+3 { // no room for a message
		return fillNAL(len(b), h == 2, true)
	}
	// Without the bytes that keep start codes out.
	r := make([]byte, 0, len(b))
	for i, z := h, 0; i < len(b); i++ {
		if z >= 2 && b[i] == 3 {
			z = 0
			continue
		}
		if b[i] == 0 {
			z++
		} else {
			z = 0
		}
		r = append(r, b[i])
	}
	var kept []byte
	end := len(bytes.TrimRight(r, "\x00")) - 1
	ok := end >= 0 && r[end] == 0x80
	for i := 0; ok && i < end; {
		at, v := i, [2]int{}
		for j := range v { // type, size
			for i < end && r[i] == 0xff {
				v[j] += 255
				i++
			}
			if i >= end {
				ok = false
				break
			}
			v[j] += int(r[i])
			i++
		}
		if !ok || v[1] > end-i {
			ok = false
			break
		}
		i += v[1]
		switch v[0] {
		// recovery point, frame packing, orientation, mastering display,
		// light level, transfer function
		case 6, 45, 47, 137, 144, 147:
			if v[1] <= 64 {
				kept = append(kept, r[at:i]...)
			}
		}
	}
	if !ok {
		kept = nil
	}
	var esc []byte
	z := 0
	for _, c := range kept {
		if z >= 2 && c <= 3 {
			esc, z = append(esc, 3), 0
		}
		if c == 0 {
			z++
		} else {
			z = 0
		}
		esc = append(esc, c)
	}
	room := len(b) - h - 1 - len(esc)
	if room == 0 {
		return b
	}
	if room < 2 {
		esc, room = nil, len(b)-h-1
	}
	out := append(make([]byte, 0, len(b)), b[:h]...)
	out = append(append(out, fillSEI(room)...), esc...)
	return append(out, 0x80)
}

// obus walks the units of an AV1 sample; all but the picture becomes padding.
func (s *scrub) obus(off, n int64) error {
	for n > 0 {
		b, err := s.bytes(off, min(n, 10))
		if err != nil {
			return err
		}
		head, first := int64(1), b[0]
		if first&0x80 != 0 {
			return errors.New("a broken AV1 unit")
		}
		if first&4 != 0 {
			head++
		}
		l := n - head
		if first&2 != 0 {
			v, done := uint64(0), false
			for i := 0; i < 8 && head < int64(len(b)) && !done; i++ {
				v |= uint64(b[head]&0x7f) << (7 * i)
				done = b[head]&0x80 == 0
				head++
			}
			if !done || v > uint64(n) {
				return errCut
			}
			l = int64(v)
		}
		if l < 0 || head+l > n {
			return errCut
		}
		switch t := first >> 3 & 15; {
		case t == 1 || t == 3 || t == 4 || t >= 6 && t <= 8 || t == 2 && l == 0:
		default:
			s.put(off, []byte{first&7 | 15<<3})
			if l > 0 {
				s.zero(off+head, l-1)
				s.put(off+head+l-1, []byte{0x80})
			}
		}
		off, n = off+head+l, n-head-l
	}
	return nil
}

// units skips n length-prefixed parameter sets in a codec's configuration,
// after f looked at each.
func units(b []byte, n int, f func(u []byte) error) ([]byte, error) {
	for ; n > 0; n-- {
		if len(b) < 2 {
			return nil, errCut
		}
		l := int(binary.BigEndian.Uint16(b))
		if l == 0 || l > len(b)-2 {
			return nil, errCut
		}
		if err := f(b[2 : 2+l]); err != nil {
			return nil, err
		}
		b = b[2+l:]
	}
	return b, nil
}

var errConfig = errors.New("a broken codec configuration")

func nalLen(b byte) (int, error) {
	if b&3 == 2 {
		return 0, errConfig
	}
	return int(b&3) + 1, nil
}

// cleanAVCC checks an H.264 configuration and clears what follows it.
func cleanAVCC(b []byte) (c videoCodec, err error) {
	if len(b) < 7 || b[0] != 1 {
		return c, errConfig
	}
	c.kind = 'a'
	if c.lenSize, err = nalLen(b[4]); err != nil {
		return c, err
	}
	is := func(types ...byte) func([]byte) error {
		return func(u []byte) error {
			if !bytes.Contains(types, []byte{u[0] & 0x1f}) {
				return errConfig
			}
			return nil
		}
	}
	rest, err := units(b[6:], int(b[5]&31), is(7, 15))
	if err != nil || len(rest) < 1 {
		return c, errConfig
	}
	if rest, err = units(rest[1:], int(rest[0]), is(8)); err != nil {
		return c, err
	}
	if len(rest) >= 4 && rest[0]&0xfc == 0xfc && rest[1]&0xf8 == 0xf8 && rest[2]&0xf8 == 0xf8 {
		if rest, err = units(rest[4:], int(rest[3]), is(13)); err != nil {
			return c, err
		}
	}
	clear(rest)
	return c, nil
}

// cleanHVCC does the same for H.265, which may hold SEI messages, too.
func cleanHVCC(b []byte) (c videoCodec, err error) {
	if len(b) < 23 || b[0] != 1 {
		return c, errConfig
	}
	c.kind = 'h'
	if c.lenSize, err = nalLen(b[21]); err != nil {
		return c, err
	}
	rest := b[23:]
	for n := int(b[22]); n > 0; n-- {
		if len(rest) < 3 {
			return c, errCut
		}
		t := rest[0] & 0x3f
		if t < 32 || t > 34 && t != 39 && t != 40 {
			return c, errConfig
		}
		rest, err = units(rest[3:], int(binary.BigEndian.Uint16(rest[1:])), func(u []byte) error {
			if u[0]>>1&0x3f != t {
				return errConfig
			}
			if t >= 39 {
				copy(u, cleanSEI(u, 2))
			}
			return nil
		})
		if err != nil {
			return c, err
		}
	}
	clear(rest)
	return c, nil
}

func cleanAV1C(b []byte) (videoCodec, error) {
	c := videoCodec{kind: '1'}
	if len(b) < 4 || b[0] != 0x81 {
		return c, errConfig
	}
	return c, inPlace(b[4:], func(s *scrub) error { return s.obus(0, s.size) })
}
