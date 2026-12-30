package backend

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
)

var (
	be32 = binary.BigEndian.Uint32
	be64 = binary.BigEndian.Uint64
)

type span struct{ from, to int64 }

func unknownBox(in, kind string) error { return fmt.Errorf("unknown box %q in %s", kind, in) }

// mp4 cleans an mp4 or QuickTime file.
func (s *scrub) mp4() error {
	var (
		mdats, keep []span
		index       bool
	)
	for at := int64(0); at < s.size; {
		b, err := s.bytes(at, min(16, s.size-at))
		if err != nil {
			return err
		}
		if len(b) < 8 {
			return errCut
		}
		head, n, kind := int64(8), int64(be32(b)), string(b[4:8])
		switch {
		case n == 0: // to the end of the file
			n = s.size - at
		case n == 1:
			if len(b) < 16 || be64(b[8:]) > uint64(s.size) {
				return errCut
			}
			head, n = 16, int64(be64(b[8:]))
		}
		if n < head || n > s.size-at {
			return errCut
		}
		if at == 0 { // NewVideo saw that it is ftyp
			if err := s.ftyp(at+head, n-head); err != nil {
				return err
			}
			at += n
			continue
		}
		switch kind {
		case "moov":
			if index {
				return errors.New("a second index")
			}
			index = true
			b, err := s.bytes(at, n)
			if err != nil {
				return err
			}
			b = slices.Clone(b)
			if keep, err = s.moov(b[head:]); err != nil {
				return err
			}
			s.put(at, b)
		case "mdat":
			mdats = append(mdats, span{at + head, at + n})
		case "moof", "mfra", "styp", "sidx", "ssix", "emsg":
			return errors.New("a fragmented mp4, export it as a plain one")
		case "udta", "meta", "uuid", "free", "skip", "wide", "pdin", "pnot", "PICT", "pict", "junk",
			"gps ", "GPS ", "frea", "scra", "thma", "thum", "sefd", "CAME", "inst", "beam", "smta", "cust":
			if kind != "free" && kind != "skip" && kind != "wide" {
				s.personal = true
			}
			s.put(at+4, []byte("free"))
			s.zero(at+head, n-head)
		default:
			return unknownBox("the file", kind)
		}
		at += n
	}
	if !index {
		return errors.New("no index in it")
	}
	// Every byte of mdat that no kept track names goes.
	slices.SortFunc(keep, func(a, b span) int { return int(a.from - b.from) })
	for _, m := range mdats {
		at := m.from
		for len(keep) > 0 && keep[0].from < m.to {
			if keep[0].from < m.from || keep[0].to > m.to {
				return errors.New("its index points outside of the pictures")
			}
			s.zero(at, keep[0].from-at)
			at = max(at, keep[0].to)
			keep = keep[1:]
		}
		s.zero(at, m.to-at)
	}
	if len(keep) > 0 {
		return errors.New("its index points outside of the pictures")
	}
	return nil
}

// ftyp leaves only general brands: QuickTime's is not played later on, and
// some name the camera's maker.
func (s *scrub) ftyp(at, n int64) error {
	if n < 8 || n > 400 || n%4 != 0 {
		return errors.New("a broken file header")
	}
	b, err := s.bytes(at, n)
	if err != nil {
		return err
	}
	b = slices.Clone(b)
	for i := 0; i < len(b); i += 4 {
		k := string(b[i : i+4])
		if i == 4 {
			clear(b[4:8])
		} else if k != "mp41" && k != "mp42" && k != "avc1" && k != "M4V " && k != "dash" && !strings.HasPrefix(k, "iso") {
			copy(b[i:], "mp42")
		}
	}
	s.put(at, b)
	return nil
}

// boxes calls f with every box in b: the box and its payload, to be changed
// in place.
func boxes(b []byte, f func(kind string, box, p []byte) error) error {
	for len(b) > 0 {
		if len(b) < 8 { // QuickTime may end a list with four zeros
			for _, c := range b {
				if c != 0 {
					return errCut
				}
			}
			return nil
		}
		n, h := uint64(be32(b)), 8
		if n == 1 && len(b) >= 16 {
			n, h = be64(b[8:]), 16
		}
		if n < uint64(h) || n > uint64(len(b)) {
			return errCut
		}
		if err := f(string(b[4:8]), b[:n:n], b[h:n:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

func dropBox(box, p []byte) {
	copy(box[4:], "free")
	clear(p)
}

// filler are the boxes that may be anywhere and never matter for playing.
func filler(kind string) bool {
	switch kind {
	case "udta", "meta", "uuid", "free", "skip", "wide":
		return true
	}
	return false
}

func (s *scrub) dropFiller(kind string, box, p []byte) {
	if kind == "udta" || kind == "meta" || kind == "uuid" {
		s.personal = true
	}
	dropBox(box, p)
}

// headBox checks a header's length for its version and clears its two times.
func headBox(p []byte, v0 int) (rest []byte, err error) {
	if len(p) == v0 && p[0] == 0 {
		clear(p[4:12])
		return p[12:], nil
	}
	if len(p) == v0+12 && p[0] == 1 {
		clear(p[4:20])
		return p[20:], nil
	}
	return nil, errors.New("a broken header in the index")
}

// moov cleans the index and says which bytes of the file its kept tracks
// use.
func (s *scrub) moov(b []byte) (keep []span, err error) {
	var had, left [2]bool // pictures, sound
	head := false
	err = boxes(b, func(kind string, box, p []byte) error {
		switch kind {
		case "mvhd":
			r, err := headBox(p, 100)
			if err != nil {
				return err
			}
			head = true
			r = r[len(r)-80:] // rate, volume, reserved, matrix, preview times, next track
			clear(r[6:16])
			clear(r[52:76])
		case "trak":
			t, err := readTrack(p)
			if err != nil {
				return err
			}
			i := slices.Index([]string{"vide", "soun"}, t.handler)
			if i >= 0 {
				had[i] = true
			}
			if i < 0 || !t.known {
				s.personal = true
				dropBox(box, p)
				return nil
			}
			left[i] = true
			if err := s.trak(p, t); err != nil {
				return err
			}
			r, err := s.samples(t)
			keep = append(keep, r...)
			return err
		case "cmov":
			return errors.New("a compressed index")
		case "mvex":
			return errors.New("a fragmented mp4, export it as a plain one")
		case "iods", "ctab":
			dropBox(box, p)
		case "gps ", "GPS ":
			s.personal = true
			dropBox(box, p)
		default:
			if !filler(kind) {
				return unknownBox("the index", kind)
			}
			s.dropFiller(kind, box, p)
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case !head:
		return nil, errors.New("no header in the index")
	case !left[0] && had[0]:
		return nil, errors.New("its picture codec is not known here")
	case !left[0]:
		return nil, errors.New("no pictures in it")
	case had[1] && !left[1]:
		return nil, errors.New("its sound codec is not known here")
	}
	return keep, nil
}

type mp4Track struct {
	handler                 string
	known                   bool // every codec of it
	codecs                  []videoCodec
	stsd, stsc, stsz, chunk []byte // stsz is as in the file, the others the entries
	wide                    bool   // chunk has 64 bit offsets
}

// readTrack looks at a track without changing it.
func readTrack(b []byte) (*mp4Track, error) {
	t := &mp4Track{}
	var walk func(kind string, box, p []byte) error
	walk = func(kind string, _, p []byte) error {
		switch kind {
		case "mdia", "minf", "stbl":
			return boxes(p, walk)
		case "hdlr":
			if len(p) < 20 {
				return errCut
			}
			// QuickTime has a second one, inside minf, for the data.
			if string(p[4:8]) != "dhlr" {
				if t.handler != "" {
					return errors.New("a track with two handlers")
				}
				t.handler = string(p[8:12])
			}
		case "stsd":
			if t.stsd != nil || len(p) < 8 {
				return errors.New("a broken sample table")
			}
			t.stsd, t.known = p, true
			if p[0] != 0 {
				t.known = false
				return nil
			}
			n := uint32(0)
			err := boxes(p[8:], func(kind string, _, _ []byte) error {
				n++
				switch kind {
				case "avc1", "avc3", "hvc1", "hev1", "av01", "vp08", "vp09",
					"mp4a", "Opus", "ac-3", "ec-3", ".mp3", "samr", "sawb":
				default:
					t.known = false
				}
				return nil
			})
			if err != nil || n == 0 || n != be32(p[4:]) {
				return errors.New("a broken sample table")
			}
		}
		return nil
	}
	if err := boxes(b, walk); err != nil {
		return nil, err
	}
	if t.handler == "" {
		return nil, errors.New("a track without a handler")
	}
	return t, nil
}

func (s *scrub) trak(b []byte, t *mp4Track) error {
	return boxes(b, func(kind string, box, p []byte) error {
		switch kind {
		case "tkhd":
			r, err := headBox(p, 84)
			if err != nil {
				return err
			}
			clear(r[4:8]) // track id, reserved
			r = r[len(r)-60:]
			clear(r[:8])
			clear(r[14:16])
		case "edts":
			return boxes(p, func(kind string, box, p []byte) error {
				if kind != "elst" {
					if !filler(kind) {
						return unknownBox("an edit list", kind)
					}
					s.dropFiller(kind, box, p)
					return nil
				}
				n := 12
				if len(p) > 0 && p[0] == 1 {
					n = 20
				}
				_, err := table(p, n)
				return err
			})
		case "mdia":
			return boxes(p, func(kind string, box, p []byte) error { return s.mdia(kind, box, p, t) })
		case "tapt", "tref", "load", "txas", "clip", "matt", "kmat", "imap", "trgr":
			dropBox(box, p)
		default:
			if !filler(kind) {
				return unknownBox("a track", kind)
			}
			s.dropFiller(kind, box, p)
		}
		return nil
	})
}

func (s *scrub) mdia(kind string, box, p []byte, t *mp4Track) error {
	switch kind {
	case "mdhd":
		_, err := headBox(p, 24)
		return err
	case "hdlr": // only the kind stays, the name often tells the maker
		clear(p[:8])
		clear(p[12:])
	case "minf":
		return boxes(p, func(kind string, box, p []byte) error { return s.minf(kind, box, p, t) })
	case "elng":
		dropBox(box, p)
	default:
		if !filler(kind) {
			return unknownBox("a track's media", kind)
		}
		s.dropFiller(kind, box, p)
	}
	return nil
}

func (s *scrub) minf(kind string, box, p []byte, t *mp4Track) error {
	switch kind {
	case "vmhd", "smhd":
		if len(p) > 12 {
			return errors.New("a broken media header")
		}
	case "hdlr":
		dropBox(box, p)
	case "dinf":
		return boxes(p, func(kind string, box, p []byte) error {
			if kind != "dref" {
				if !filler(kind) {
					return unknownBox("a data reference", kind)
				}
				s.dropFiller(kind, box, p)
				return nil
			}
			if len(p) < 8 {
				return errCut
			}
			return boxes(p[8:], func(kind string, _, p []byte) error {
				if len(p) < 4 || p[3]&1 == 0 {
					return errors.New("its pictures are in another file")
				}
				clear(p[4:])
				return nil
			})
		})
	case "stbl":
		return boxes(p, func(kind string, box, p []byte) error { return s.stbl(kind, box, p, t) })
	default:
		if !filler(kind) {
			return unknownBox("a track's media information", kind)
		}
		s.dropFiller(kind, box, p)
	}
	return nil
}

// table is the entries of a counted list, n bytes each. What follows them is
// cleared.
func table(p []byte, n int) ([]byte, error) {
	if len(p) < 8 || uint64(be32(p[4:]))*uint64(n) > uint64(len(p)-8) {
		return nil, errCut
	}
	end := 8 + int(be32(p[4:]))*n
	clear(p[end:])
	return p[8:end], nil
}

func (s *scrub) stbl(kind string, box, p []byte, t *mp4Track) (err error) {
	once := func(to *[]byte, n int) error {
		if *to != nil {
			return errors.New("a second sample table")
		}
		*to, err = table(p, n)
		return err
	}
	switch kind {
	case "stsd":
		return boxes(p[8:], func(kind string, _, p []byte) error {
			c, err := s.entry(kind, p, t.handler == "vide")
			t.codecs = append(t.codecs, c)
			return err
		})
	case "stts", "ctts":
		_, err = table(p, 8)
	case "stss":
		_, err = table(p, 4)
	case "stsc":
		return once(&t.stsc, 12)
	case "stco":
		return once(&t.chunk, 4)
	case "co64":
		t.wide = true
		return once(&t.chunk, 8)
	case "stsz":
		if t.stsz != nil || len(p) < 12 {
			return errors.New("a broken sample table")
		}
		end := uint64(12)
		if be32(p[4:]) == 0 {
			end += 4 * uint64(be32(p[8:]))
		}
		if end > uint64(len(p)) {
			return errCut
		}
		clear(p[end:])
		t.stsz = p[:end]
	case "cslg", "sdtp", "sbgp", "sgpd", "stps", "stsh", "subs", "padb", "stdp":
		dropBox(box, p) // hints
	default:
		if !filler(kind) {
			return unknownBox("a sample table", kind)
		}
		s.dropFiller(kind, box, p)
	}
	return err
}

// entry cleans the description of a codec.
func (s *scrub) entry(kind string, p []byte, video bool) (c videoCodec, err error) {
	n := 28
	if video {
		n = 78
	}
	if len(p) < n {
		return c, errCut
	}
	clear(p[:6])
	if video {
		clear(p[8:24]) // version, vendor, quality
		clear(p[36:40])
		clear(p[42:74]) // the compressor's name
	} else {
		switch p[9] {
		case 1:
			n += 16
		case 2:
			n += 36
		}
		clear(p[10:16]) // revision, vendor
		if p[8] != 0 || p[9] > 2 || len(p) < n {
			return c, errConfig
		}
	}
	var walk func(kind string, box, p []byte) error
	walk = func(kind string, box, p []byte) error {
		size := func(ok bool) error {
			if !ok {
				return errConfig
			}
			return nil
		}
		var err error
		switch kind {
		case "avcC":
			c, err = cleanAVCC(p)
		case "hvcC":
			c, err = cleanHVCC(p)
		case "av1C":
			c, err = cleanAV1C(p)
		case "vpcC":
			err = size(len(p) == 12)
		case "esds":
			err = cleanESDS(p)
		case "colr":
			if len(p) > 11 || len(p) < 10 || string(p[:3]) != "ncl" { // a colour profile, with text in it
				dropBox(box, p)
			}
		case "pasp", "amve":
			err = size(len(p) == 8)
		case "clap":
			err = size(len(p) == 32)
		case "btrt":
			err = size(len(p) == 12)
		case "fiel":
			err = size(len(p) == 2)
		case "mdcv":
			err = size(len(p) == 24)
		case "clli", "frma":
			err = size(len(p) == 4)
		case "dOps":
			err = size(len(p) == 11 && p[10] == 0 || len(p) > 11 && p[10] != 0 && len(p) == 13+int(p[1]))
		case "dac3":
			err = size(len(p) == 3)
		case "dec3":
			err = size(len(p) <= 32)
		case "damr":
			if err = size(len(p) == 9); err == nil {
				clear(p[:5]) // the vendor
			}
		case "wave": // QuickTime puts a sound codec's boxes in here
			return boxes(p, walk)
		case "mp4a", "\x00\x00\x00\x00": // in wave, without a meaning
			clear(p)
		case "dvcC", "dvvC", "dvwC", "vexu", "hfov", "lhvC", "chan", "chrm", "gama", "SmDm", "CoLL", "cost", "srat", "sgpd":
			dropBox(box, p)
		default:
			if !filler(kind) {
				return unknownBox("a codec's description", kind)
			}
			s.dropFiller(kind, box, p)
		}
		return err
	}
	if err := boxes(p[n:], walk); err != nil {
		return c, err
	}
	want := map[string]byte{"avc1": 'a', "avc3": 'a', "hvc1": 'h', "hev1": 'h', "av01": '1'}[kind]
	if c.kind != want {
		return c, errConfig
	}
	return c, nil
}

// cleanESDS clears the descriptors that decoding does not need.
func cleanESDS(p []byte) error {
	if len(p) < 4 {
		return errCut
	}
	var walk func(b []byte, in byte) error
	walk = func(b []byte, in byte) error {
		for len(b) > 0 {
			tag, n, i := b[0], 0, 1
			for more := true; more; i++ {
				if i >= len(b) || i > 4 {
					return errConfig
				}
				n, more = n<<7|int(b[i]&0x7f), b[i]&0x80 != 0
			}
			if n > len(b)-i {
				return errConfig
			}
			d := b[i : i+n]
			b = b[i+n:]
			switch {
			case in == 0 && tag == 3:
				if n < 3 || d[2]&0x40 != 0 { // the stream is somewhere else
					return errConfig
				}
				at := 3
				if d[2]&0x80 != 0 {
					at += 2
				}
				if d[2]&0x20 != 0 {
					at += 2
				}
				if at > n {
					return errConfig
				}
				clear(b) // nothing belongs behind it
				return walk(d[at:], 3)
			case in == 3 && tag == 4:
				if n < 13 {
					return errConfig
				}
				if err := walk(d[13:], 4); err != nil {
					return err
				}
			case in == 4 && tag == 5 && n <= 64, in == 3 && tag == 6 && n <= 1:
			case in == 0:
				return errConfig
			default:
				clear(d)
			}
		}
		return nil
	}
	return walk(p[4:], 0)
}

// samples walks a track's samples and says where they are.
func (s *scrub) samples(t *mp4Track) (keep []span, err error) {
	if t.stsz == nil || t.stsc == nil || t.chunk == nil {
		return nil, errors.New("a sample table is missing")
	}
	broken := errors.New("a broken sample table")
	same, count := int64(be32(t.stsz[4:])), int64(be32(t.stsz[8:]))
	size := func(i int64) int64 {
		if same != 0 {
			return same
		}
		return int64(be32(t.stsz[12+4*i:]))
	}
	width := 4
	if t.wide {
		width = 8
	}
	next, run := int64(0), t.stsc
	var per int64
	var codec videoCodec
	for c := 0; c < len(t.chunk)/width && next < count; c++ {
		if len(run) > 0 && int64(be32(run)) <= int64(c+1) {
			per = int64(be32(run[4:]))
			d := be32(run[8:])
			if int64(be32(run)) != int64(c+1) || per == 0 || d == 0 || uint64(d) > uint64(len(t.codecs)) {
				return nil, broken
			}
			codec, run = t.codecs[d-1], run[12:]
		}
		if per == 0 {
			return nil, broken
		}
		var at int64
		if t.wide {
			at = int64(be64(t.chunk[c*8:]))
		} else {
			at = int64(be32(t.chunk[c*4:]))
		}
		if at < 0 || at > s.size {
			return nil, errCut
		}
		from, n := at, min(per, count-next)
		if same != 0 && codec.kind == 0 {
			if same > (s.size-at)/n {
				return nil, errCut
			}
			at += n * same
		} else {
			for i := next; i < next+n; i++ {
				l := size(i)
				if l > s.size-at {
					return nil, errCut
				}
				if err := s.sample(codec, at, l); err != nil {
					return nil, err
				}
				at += l
			}
		}
		next += n
		if at > from {
			keep = append(keep, span{from, at})
		}
	}
	if next < count {
		return nil, broken
	}
	return keep, nil
}
