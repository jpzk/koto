package backend

import (
	"bytes"
	"encoding/binary"
	"io"
	"math/rand"
	"strings"
	"testing"
)

// place is planted wherever a camera may write where it was, maker wherever
// it may write what it is.
const (
	place = "+52.5200+013.4050/"
	maker = "Pocketcam 9 Pro"
	dirt  = place + maker
)

func cat(bs ...[]byte) []byte { return bytes.Join(bs, nil) }

func u16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func u32(vs ...int) (b []byte) {
	for _, v := range vs {
		b = binary.BigEndian.AppendUint32(b, uint32(v))
	}
	return b
}

// box is an mp4 box.
func box(kind string, p ...[]byte) []byte {
	b := cat(p...)
	return cat(u32(len(b)+8), []byte(kind), b)
}

// nalu is a NAL unit behind its length.
func nalu(b ...[]byte) []byte { n := cat(b...); return cat(u32(len(n)), n) }

func pad(s string, n int) []byte { return append([]byte(s), make([]byte, n-len(s))...) }

func coded(first byte, n int) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(int64(first)*1000 + int64(n))).Read(b)
	b[0] = first
	return b
}

// sei is an H.264 or H.265 unit with a place in a message for user data and
// a recovery point that has to stay.
func sei(head ...byte) []byte {
	user := pad(dirt, 300)
	return cat(head, []byte{5, 255, 45}, bytes.ReplaceAll(user, []byte{0, 0}, []byte{0, 1}), []byte{6, 1, 0xc4, 0x80})
}

type sample struct {
	dirty []byte // as the camera wrote it
	keep  []byte // what has to be in the output unchanged
}

func h264() (entry []byte, ss []sample) {
	slice := nalu(coded(0x65, 4000))
	conf := cat([]byte{1, 0x42, 0, 30, 0xff, 0xe1}, u16(4), []byte{0x67, 0x42, 0, 30}, []byte{1}, u16(3), []byte{0x68, 1, 2}, []byte(dirt))
	return cat(videoEntry(), box("avcC", conf), box("colr", []byte("prof"+dirt)), box("pasp", u32(1, 1)), box("uuid", []byte(dirt))),
		[]sample{
			{cat(nalu(sei(6)), slice), slice},
			{cat(slice, nalu([]byte{24}, []byte(dirt))), slice},
		}
}

func h265() (entry []byte, ss []sample) {
	slice := nalu(coded(19<<1, 4000))
	s := sei(39<<1, 1)
	conf := cat(make([]byte, 21), []byte{0xff, 2}, []byte{33, 0, 1}, u16(4), []byte{33 << 1, 1, 2, 3}, []byte{39, 0, 1}, u16(len(s)), s)
	conf[0] = 1
	return cat(videoEntry(), box("hvcC", conf), box("dvvC", []byte(dirt))),
		[]sample{{cat(nalu(s), slice, nalu([]byte{62 << 1, 1}, []byte(dirt))), slice}, {slice, slice}}
}

func av1() (entry []byte, ss []sample) {
	frame := cat([]byte{6<<3 | 2, 0xa0, 0x1f}, coded(1, 4000))
	meta := cat([]byte{5<<3 | 2, byte(len(dirt))}, []byte(dirt))
	return cat(videoEntry(), box("av1C", []byte{0x81, 0, 0, 0}, meta)),
		[]sample{{cat(meta, frame), frame}, {cat(frame, meta), frame}}
}

func videoEntry() []byte {
	return cat(make([]byte, 6), u16(1), make([]byte, 4), []byte("cam9"), u32(0, 0), u16(1920), u16(1080), u32(0x480000, 0x480000, 0),
		u16(1), pad(maker, 32), u16(24), u16(0xffff))
}

type mp4Opt struct {
	mov   bool
	codec string // of the pictures
	entry []byte
	ss    []sample
	extra map[string][]byte // more boxes, by the box they go into
}

// makeMP4 is a file as a phone writes it, pictures before the index: a
// picture and a sound track, a track of places, and dirt between samples.
func makeMP4(o mp4Opt) (file []byte, keep [][]byte) {
	brand := "isom"
	if o.mov {
		brand = "qt  "
	}
	head := box("ftyp", []byte(brand), u32(0), []byte(brand), []byte("CAEP"))
	head = cat(head, box("wide"), box("uuid", []byte(dirt)))
	mdat := []byte(dirt)
	at := func() int { return len(head) + 8 + len(mdat) }
	var vsz, voff, ssz, soff, gsz, goff []byte
	for i, s := range o.ss {
		voff, vsz = append(voff, u32(at())...), append(vsz, u32(len(s.dirty))...)
		mdat = append(mdat, s.dirty...)
		keep = append(keep, s.keep)
		goff, gsz = append(goff, u32(at())...), append(gsz, u32(len(dirt))...)
		mdat = append(mdat, dirt...)
		snd := coded(byte(0x20+i), 300)
		soff, ssz = append(soff, u32(at())...), append(ssz, u32(len(snd))...)
		mdat = append(mdat, snd...)
		keep = append(keep, snd)
	}
	mdat = append(mdat, dirt...)
	n := len(o.ss)
	const dated = 0x41424344
	trak := func(handler, mhd, codec string, entry, sizes, offs []byte) []byte {
		x := func(in string) []byte {
			if handler == "vide" {
				return o.extra[in]
			}
			return nil
		}
		return box("trak",
			box("tkhd", u32(3, dated, dated, 1, 0, 100), make([]byte, 60)),
			box("tapt", []byte(dirt)), box("udta", box("name", []byte(dirt))), x("trak"),
			box("mdia",
				box("mdhd", u32(0, dated, dated, 1000, 100, 0x55c40000)),
				box("hdlr", u32(0), []byte("mhlr"+handler+"appl"), u32(0, 0), []byte(dirt)), x("mdia"),
				box("minf", box(mhd, make([]byte, 8)),
					box("hdlr", u32(0), []byte("dhlrurl appl"), u32(0, 0), []byte(dirt)), x("minf"),
					box("dinf", box("dref", u32(0, 1), box("url ", u32(1), []byte(dirt)))),
					box("stbl",
						box("stsd", u32(0, 1), box(codec, entry, x("entry"))),
						box("stts", u32(0, 1, n, 50)),
						box("stsc", u32(0, 1, 1, 1, 1)),
						box("stsz", u32(0, 0, n), sizes),
						box("stco", u32(0, n), offs, []byte(dirt)),
						box("sgpd", []byte(dirt)), x("stbl")))))
	}
	config := cat([]byte{4, byte(13 + 4 + 2 + len(dirt)), 0x40, 0x15}, make([]byte, 11), []byte{5, 2, 0x12, 0x10}, []byte{0x14, byte(len(dirt))}, []byte(dirt))
	es := cat([]byte{3, byte(3 + len(config)), 0, 1, 0}, config, []byte(dirt))
	sound := cat(make([]byte, 6), u16(1), make([]byte, 8), u16(2), u16(16), u32(0, 48000<<16))
	if o.mov {
		sound[9] = 1
		copy(sound[12:], "cam9")
		sound = cat(sound, u32(1024, 0, 0, 2), box("wave", box("frma", []byte("mp4a")), box("mp4a", []byte("cam9")), box("esds", u32(0), es), u32(8, 0)))
	} else {
		sound = cat(sound, box("esds", u32(0), es))
	}
	mvhd := cat(u32(0, dated, dated, 1000, 100, 0x10000, 0x1000000, 0, 0), make([]byte, 36), pad(place, 24), u32(9))
	moov := box("moov", box("mvhd", mvhd),
		trak("vide", "vmhd", o.codec, o.entry, vsz, voff),
		trak("soun", "smhd", "mp4a", sound, ssz, soff),
		trak("meta", "gmhd", "mebx", []byte(dirt), gsz, goff),
		// the second sound of a newer phone, in a codec nobody knows
		trak("soun", "smhd", "apac", sound, gsz, goff),
		box("udta", box("\xa9xyz", []byte(dirt)), box("loci", []byte(dirt)), u32(0)),
		box("meta", box("keys", []byte("com.apple.quicktime.location.ISO6709")), box("ilst", []byte(dirt))),
		box("gps ", []byte(dirt)), o.extra["moov"])
	return cat(head, box("mdat", mdat), moov, box("sefd", []byte(dirt)), o.extra["file"]), keep
}

// el is a webm element.
func el(id uint32, p ...[]byte) []byte {
	b := cat(p...)
	return cat(bytes.TrimLeft(u32(int(id)), "\x00"), []byte{0x10 | byte(len(b)>>24)}, u32(len(b))[1:], b)
}

// openEl is one without a length, as browsers record.
func openEl(id uint32, p ...[]byte) []byte { return cat(u32(int(id)), []byte{0xff}, cat(p...)) }

type webmOpt struct {
	open  bool
	extra map[string][]byte
}

func makeWebM(o webmOpt) (file []byte, keep [][]byte) {
	big := el
	if o.open {
		big = openEl
	}
	no := func(id uint32, v byte) []byte { return el(id, []byte{v}) }
	opus := cat([]byte("OpusHead\x01\x02"), make([]byte, 9))
	comment := cat([]byte("\x03vorbis"), []byte{byte(len(maker)), 0, 0, 0}, []byte(maker), []byte{1, 0, 0, 0, byte(len(place)), 0, 0, 0}, []byte(place), []byte{1})
	vorbis := cat([]byte{2, 30, byte(len(comment))}, coded(1, 30), comment, coded(5, 99))
	frame, meta := cat([]byte{6<<3 | 2, 0xa0, 0x1f}, coded(1, 4000)), cat([]byte{5<<3 | 2, byte(len(dirt))}, []byte(dirt))
	v1, v2, a1, a2 := coded(0x10, 3000), coded(0x11, 2000), coded(3, 200), coded(4, 200)
	block := func(track byte, p ...[]byte) []byte { return cat([]byte{0x80 | track, 0, 0, 0x80}, cat(p...)) }
	return cat(
		el(0x1a45dfa3, no(0x4286, 1), no(0x42f7, 1), no(0x42f2, 4), no(0x42f3, 8), el(idDocType, []byte("webm")), no(0x4287, 4), no(0x4285, 2)),
		big(idSegment,
			el(idSeekHead,
				el(idSeek, el(idSeekID, u32(idInfo)), el(0x53ac, u32(100))),
				el(idSeek, el(idSeekID, u32(idTags)), el(0x53ac, u32(900)))),
			el(idVoid, []byte(dirt)),
			el(idInfo, el(0x2ad7b1, u32(1000000)), el(0x4d80, []byte(maker)), el(0x5741, []byte(maker)), el(0x7ba9, []byte(dirt)),
				el(0x4461, []byte(place[:8])), el(0x7384, []byte(dirt)), o.extra["info"]),
			el(idTracks,
				el(idTrack, no(idTrackNo, 1), el(idTrackUID, []byte(place[:8])), no(idKind, 1), el(idCodecID, []byte("V_VP9")), el(0x536e, []byte(dirt)),
					el(0x258688, []byte(maker)), el(idPrivate, []byte(dirt)), el(0xe0, no(0xb0, 64), no(0xba, 64), o.extra["video"]), o.extra["track"]),
				el(idTrack, no(idTrackNo, 2), el(idTrackUID, u32(7)), no(idKind, 2), el(idCodecID, []byte("A_OPUS")), el(idPrivate, opus), el(0xe1, el(0xb5, u32(0x473b8000)))),
				el(idTrack, no(idTrackNo, 3), no(idKind, 0x11), el(idCodecID, []byte("S_TEXT/UTF8")), el(idPrivate, []byte(dirt))),
				el(idTrack, no(idTrackNo, 4), no(idKind, 2), el(idCodecID, []byte("A_VORBIS")), el(idPrivate, vorbis)),
				el(idTrack, no(idTrackNo, 5), no(idKind, 1), el(idCodecID, []byte("V_AV1")), el(idPrivate, []byte{0x81, 0, 0, 0}, meta))),
			big(idCluster, no(0xe7, 0), el(0xa3, block(1, v1)), el(0xa3, block(2, a1)), el(0xa3, block(3, []byte(dirt))),
				el(0xa0, el(0xa1, block(3, []byte(dirt))), no(0x9b, 9)), el(idVoid, []byte(dirt)),
				el(0xa3, block(5, meta, frame))),
			big(idCluster, no(0xe7, 90), el(idCRC, []byte(place[:4])),
				el(0xa0, el(0xa1, block(1, v2)), el(0x75a1, []byte(dirt)), no(0xfb, 9)), el(0xa3, block(4, a2)), o.extra["cluster"]),
			el(idCues, el(0xbb, no(0xb3, 0), el(0xb7, no(0xf7, 1), el(0xf1, u32(500))))),
			el(idTags, el(0x7373, el(0x67c8, el(0x45a3, []byte("LOCATION")), el(0x4487, []byte(dirt))))),
			el(idAttach, []byte(dirt)), el(idChapters, []byte(dirt)), o.extra["segment"]),
	), [][]byte{v1, v2, a1, a2, frame}
}

func videoFiles() map[string]struct {
	file []byte
	keep [][]byte
	mime string
} {
	type f = struct {
		file []byte
		keep [][]byte
		mime string
	}
	out := map[string]f{}
	for name, c := range map[string]struct {
		codec string
		mov   bool
		make  func() ([]byte, []sample)
	}{"mp4 h264": {"avc1", false, h264}, "mov h265": {"hvc1", true, h265}, "mov h264": {"avc1", true, h264}, "mp4 av1": {"av01", false, av1}} {
		e, ss := c.make()
		b, keep := makeMP4(mp4Opt{mov: c.mov, codec: c.codec, entry: e, ss: ss})
		out[name] = f{b, keep, "video/mp4"}
	}
	b, keep := makeWebM(webmOpt{})
	out["webm"] = f{b, keep, "video/webm"}
	b, keep = makeWebM(webmOpt{open: true})
	out["webm as recorded"] = f{b, keep, "video/webm"}
	return out
}

func cleaned(t testing.TB, b []byte) (Video, []byte) {
	t.Helper()
	v, err := NewVideo(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(v.Reader())
	if err != nil {
		t.Fatal(err)
	}
	return v, out
}

func TestVideoNoPlace(t *testing.T) {
	for name, f := range videoFiles() {
		t.Run(name, func(t *testing.T) {
			if n := bytes.Count(f.file, []byte(place)); n < 10 {
				t.Fatalf("the test file has only %d places", n)
			}
			v, out := cleaned(t, f.file)
			for _, s := range []string{place, place[:8], maker, "cam9", "CAEP", "location", "LOCATION", "qt  ", "\x41\x42\x43\x44"} {
				if i := bytes.Index(out, []byte(s)); i >= 0 {
					t.Errorf("%q is still there: %q", s, out[max(0, i-40):i+len(s)])
				}
			}
			if len(out) != len(f.file) || v.Size() != int64(len(out)) {
				t.Errorf("%d bytes, was %d", len(out), len(f.file))
			}
			for i, k := range f.keep {
				if at := bytes.Index(f.file, k); at < 0 || !bytes.Equal(out[at:at+len(k)], k) {
					t.Errorf("sample %d changed", i)
				}
			}
			if v.Mime() != f.mime || !v.PersonalRemoved() {
				t.Errorf("mime %q, personal %v", v.Mime(), v.PersonalRemoved())
			}
			// What comes out is a whole file by the same rules, and clean.
			if _, again := cleaned(t, out); !bytes.Equal(again, out) {
				t.Error("cleaning the result changes it again")
			}
			if strings.Contains(name, "h26") && !bytes.Contains(out, []byte{6, 1, 0xc4, 0x80}) {
				t.Error("the recovery point is gone")
			}
		})
	}
}

func TestVideoRefused(t *testing.T) {
	e, ss := h264()
	mp4 := func(in string, b []byte) []byte {
		f, _ := makeMP4(mp4Opt{codec: "avc1", entry: e, ss: ss, extra: map[string][]byte{in: b}})
		return f
	}
	webm := func(in string, b []byte) []byte {
		f, _ := makeWebM(webmOpt{extra: map[string][]byte{in: b}})
		return f
	}
	cases := map[string][]byte{"empty": nil, "text": []byte("hello, this is not a video"),
		"fragmented": mp4("file", box("moof")), "fragmented index": mp4("moov", box("mvex")), "compressed index": mp4("moov", box("cmov")),
		"other codec":        bytes.ReplaceAll(mp4("", nil), []byte("avc1"), []byte("encv")),
		"other file":         bytes.Replace(mp4("", nil), []byte("url \x00\x00\x00\x01"), []byte("url \x00\x00\x00\x00"), 1),
		"encrypted":          webm("track", el(0x6d80)),
		"two configurations": webm("track", el(idPrivate, []byte{1, 1, 0})), // the first one, long and dirty, would stay
		"matroska":           bytes.Replace(webm("", nil), []byte("webm"), []byte("mkv\x00"), 1),
	}
	for _, in := range []string{"file", "moov", "trak", "mdia", "minf", "stbl", "entry"} {
		cases["unknown box in "+in] = mp4(in, box("GPSx", []byte(dirt)))
	}
	for _, in := range []string{"info", "video", "track", "cluster", "segment"} {
		cases["unknown element in "+in] = webm(in, el(0x4fff, []byte(dirt)))
	}
	for name, b := range cases {
		if _, err := NewVideo(bytes.NewReader(b), int64(len(b))); err == nil || !strings.HasPrefix(err.Error(), "not sent: ") {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(name, "unknown") && !strings.Contains(err.Error(), "unknown") {
			t.Errorf("%s: refused for another reason: %v", name, err)
		}
	}
	if _, err := NewVideo(bytes.NewReader(nil), VideoMax+1); err == nil || !strings.Contains(err.Error(), "100 MiB") {
		t.Errorf("too large: %v", err)
	}
}

// Cut and damaged files are refused or cleaned, never a crash, and never
// longer or shorter than they were.
func TestVideoDamaged(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for name, f := range videoFiles() {
		for i := range 800 {
			b := bytes.Clone(f.file)
			for range 1 + i%3 {
				b[r.Intn(len(b))] = []byte{0, 1, 0x7f, 0x80, 0xff, byte(r.Int())}[r.Intn(6)]
			}
			if i%4 == 0 {
				b = b[:r.Intn(len(b))]
			}
			v, err := NewVideo(bytes.NewReader(b), int64(len(b)))
			if err != nil {
				continue
			}
			if n, err := io.Copy(io.Discard, v.Reader()); err != nil || n != int64(len(b)) {
				t.Fatalf("%s: %d bytes of %d, %v", name, n, len(b), err)
			}
		}
	}
}

// Every length of a unit can be filled, and what fills it reads as filler.
func TestVideoFill(t *testing.T) {
	for n := 2; n < 1200; n++ {
		b := fillSEI(n)
		if len(b) != n {
			t.Fatalf("%d bytes for %d", len(b), n)
		}
		for i := 0; i < n; {
			if b[i] != 3 {
				t.Fatalf("length %d: message type %d", n, b[i])
			}
			size := 0
			for i++; b[i] == 0xff; i++ {
				size += 255
			}
			if i += 1 + size + int(b[i]); i > n {
				t.Fatalf("length %d: a message past the end", n)
			}
		}
	}
	for l := 1; l < 600; l++ {
		for _, hevc := range []bool{false, true} {
			for _, slice := range []bool{false, true} {
				if b := fillNAL(l, hevc, slice); len(b) != l || bytes.Contains(b, []byte{0, 0}) {
					t.Fatalf("a unit of %d bytes: % x", l, b)
				}
			}
		}
	}
}

// A place in the title alone is removed and said to be; without one the
// preview claims nothing.
func TestVideoTitleIsPersonal(t *testing.T) {
	for _, title := range []string{place, ""} {
		info := el(0x2ad7b1, u32(1000000))
		if title != "" {
			info = cat(info, el(0x7ba9, []byte(title)))
		}
		v, out := cleaned(t, cat(
			el(0x1a45dfa3, el(idDocType, []byte("webm"))),
			el(idSegment, el(idInfo, info),
				el(idTracks, el(idTrack, el(idTrackNo, []byte{1}), el(idKind, []byte{1}), el(idCodecID, []byte("V_VP8")))),
				el(idCluster, el(0xe7, []byte{0}), el(0xa3, []byte{0x81, 0, 0, 0x80}, coded(0x10, 100))))))
		if v.PersonalRemoved() != (title != "") || bytes.Contains(out, []byte(place)) {
			t.Errorf("title %q: personal %v", title, v.PersonalRemoved())
		}
	}
}
