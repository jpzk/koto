package main

// A small QR code encoder (ISO/IEC 18004), byte mode, versions 1-10, error
// correction L or M: enough for the pairing link koto-web prints. Written
// here so the bridge keeps its no-new-module rule (go.mod).

import (
	"errors"
	"strings"
)

type qrECC int

const (
	qrL qrECC = iota
	qrM
)

// qrBlocks per version (index 1..10) and level: ec codewords per block,
// then (count, data codewords) for group 1 and group 2.
var qrBlocks = [2][11][5]int{
	qrL: {{}, {7, 1, 19, 0, 0}, {10, 1, 34, 0, 0}, {15, 1, 55, 0, 0}, {20, 1, 80, 0, 0}, {26, 1, 108, 0, 0},
		{18, 2, 68, 0, 0}, {20, 2, 78, 0, 0}, {24, 2, 97, 0, 0}, {30, 2, 116, 0, 0}, {18, 2, 68, 2, 69}},
	qrM: {{}, {10, 1, 16, 0, 0}, {16, 1, 28, 0, 0}, {26, 1, 44, 0, 0}, {18, 2, 32, 0, 0}, {24, 2, 43, 0, 0},
		{16, 4, 27, 0, 0}, {18, 4, 31, 0, 0}, {22, 2, 38, 2, 39}, {22, 3, 36, 2, 37}, {26, 4, 43, 1, 44}},
}

var qrAlign = [11][]int{{}, {}, {6, 18}, {6, 22}, {6, 26}, {6, 30}, {6, 34}, {6, 22, 38}, {6, 24, 42}, {6, 26, 46}, {6, 28, 50}}

// qrCode is a square of modules, true = dark.
type qrCode struct {
	size int
	mod  [][]bool
	fn   [][]bool // function patterns, not data
}

func (q *qrCode) dataCap(v int, e qrECC) int {
	b := qrBlocks[e][v]
	return b[1]*b[2] + b[3]*b[4]
}

// qrEncode picks the smallest version that holds data at level e.
func qrEncode(data []byte, e qrECC) (*qrCode, error) {
	for v := 1; v <= 10; v++ {
		cc := 8
		if v >= 10 {
			cc = 16
		}
		q := &qrCode{}
		if 4+cc+8*len(data) > 8*q.dataCap(v, e) {
			continue
		}
		return qrBuild(data, v, e, cc), nil
	}
	return nil, errors.New("qr: data too long")
}

func qrBuild(data []byte, v int, e qrECC, cc int) *qrCode {
	q := &qrCode{size: 4*v + 17}
	q.mod = make([][]bool, q.size)
	q.fn = make([][]bool, q.size)
	for i := range q.mod {
		q.mod[i] = make([]bool, q.size)
		q.fn[i] = make([]bool, q.size)
	}
	// Bit stream: mode 0100, count, bytes, terminator, pad.
	capBytes := q.dataCap(v, e)
	var bits []bool
	put := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, val>>i&1 == 1)
		}
	}
	put(4, 4)
	put(len(data), cc)
	for _, b := range data {
		put(int(b), 8)
	}
	put(0, min(4, capBytes*8-len(bits)))
	for len(bits)%8 != 0 {
		bits = append(bits, false)
	}
	cw := make([]byte, 0, capBytes)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := range 8 {
			if bits[i+j] {
				b |= 0x80 >> j
			}
		}
		cw = append(cw, b)
	}
	for p := 0; len(cw) < capBytes; p++ {
		cw = append(cw, [2]byte{0xEC, 0x11}[p%2])
	}
	// Blocks, error correction, interleave.
	bl := qrBlocks[e][v]
	var dataB, ecB [][]byte
	off := 0
	for g := range 2 {
		n, k := bl[1+2*g], bl[2+2*g]
		for range n {
			d := cw[off : off+k]
			off += k
			dataB = append(dataB, d)
			ecB = append(ecB, rsRemainder(d, bl[0]))
		}
	}
	var out []byte
	for i := 0; ; i++ {
		any := false
		for _, d := range dataB {
			if i < len(d) {
				out = append(out, d[i])
				any = true
			}
		}
		if !any {
			break
		}
	}
	for i := range bl[0] {
		for _, x := range ecB {
			out = append(out, x[i])
		}
	}
	q.functions(v)
	q.place(out)
	best, bestScore := 0, -1
	for m := range 8 {
		q.mask(m)
		q.format(e, m)
		if s := q.penalty(); bestScore < 0 || s < bestScore {
			best, bestScore = m, s
		}
		q.mask(m) // undo (xor)
	}
	q.mask(best)
	q.format(e, best)
	return q
}

func (q *qrCode) set(x, y int, dark bool) {
	q.mod[y][x] = dark
	q.fn[y][x] = true
}

func (q *qrCode) functions(v int) {
	n := q.size
	for i := range n {
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	finder := func(cx, cy int) {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := cx+dx, cy+dy
				if x < 0 || y < 0 || x >= n || y >= n {
					continue
				}
				d := max(abs(dx), abs(dy))
				q.set(x, y, d != 2 && d != 4)
			}
		}
	}
	finder(3, 3)
	finder(n-4, 3)
	finder(3, n-4)
	al := qrAlign[v]
	for i, ax := range al {
		for j, ay := range al {
			last := len(al) - 1
			if (i == 0 && j == 0) || (i == 0 && j == last) || (i == last && j == 0) {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.set(ax+dx, ay+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	q.format(qrL, 0) // reserve the format areas; rewritten later
	if v >= 7 {
		rem := v
		for range 12 {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := v<<12 | rem
		for i := range 18 {
			dark := bits>>i&1 == 1
			a, b := n-11+i%3, i/3
			q.set(a, b, dark)
			q.set(b, a, dark)
		}
	}
}

func (q *qrCode) format(e qrECC, m int) {
	ecBits := map[qrECC]int{qrL: 1, qrM: 0}[e]
	d := ecBits<<3 | m
	rem := d
	for range 10 {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	bits := (d<<10 | rem) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 == 1 }
	n := q.size
	for i := range 6 {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := range 8 {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true)
}

func (q *qrCode) place(data []byte) {
	n := q.size
	i := 0
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := range n {
			for j := range 2 {
				x := right - j
				y := vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if q.fn[y][x] {
					continue
				}
				if i < len(data)*8 {
					q.mod[y][x] = data[i>>3]>>(7-i&7)&1 == 1
					i++
				}
			}
		}
	}
}

func (q *qrCode) mask(m int) {
	for y := range q.size {
		for x := range q.size {
			if q.fn[y][x] {
				continue
			}
			var f bool
			switch m {
			case 0:
				f = (x+y)%2 == 0
			case 1:
				f = y%2 == 0
			case 2:
				f = x%3 == 0
			case 3:
				f = (x+y)%3 == 0
			case 4:
				f = (x/3+y/2)%2 == 0
			case 5:
				f = x*y%2+x*y%3 == 0
			case 6:
				f = (x*y%2+x*y%3)%2 == 0
			case 7:
				f = ((x+y)%2+x*y%3)%2 == 0
			}
			if f {
				q.mod[y][x] = !q.mod[y][x]
			}
		}
	}
}

// penalty scores a masked symbol (lower is easier to scan).
func (q *qrCode) penalty() int {
	n := q.size
	p := 0
	at := func(x, y int, col bool) bool {
		if col {
			return q.mod[x][y]
		}
		return q.mod[y][x]
	}
	for _, col := range []bool{false, true} {
		for y := range n {
			run := 1
			for x := 1; x <= n; x++ {
				if x < n && at(x, y, col) == at(x-1, y, col) {
					run++
					continue
				}
				if run >= 5 {
					p += run - 2
				}
				run = 1
			}
			for x := 0; x+10 < n; x++ {
				var s strings.Builder
				for k := range 11 {
					if at(x+k, y, col) {
						s.WriteByte('1')
					} else {
						s.WriteByte('0')
					}
				}
				if t := s.String(); t == "10111010000" || t == "00001011101" {
					p += 40
				}
			}
		}
	}
	dark := 0
	for y := range n {
		for x := range n {
			if q.mod[y][x] {
				dark++
			}
			if x+1 < n && y+1 < n {
				c := q.mod[y][x]
				if q.mod[y][x+1] == c && q.mod[y+1][x] == c && q.mod[y+1][x+1] == c {
					p += 3
				}
			}
		}
	}
	total := n * n
	k := (abs(dark*20-total*10)+total-1)/total - 1
	return p + max(k, 0)*10
}

func abs(a int) int {
	if a < 0 {
		return -a
	}
	return a
}

// gf256 log/exp tables, primitive polynomial 0x11d.
var gfExp, gfLog = func() (e [512]byte, l [256]byte) {
	x := 1
	for i := range 255 {
		e[i] = byte(x)
		l[x] = byte(i)
		x <<= 1
		if x&0x100 != 0 {
			x ^= 0x11d
		}
	}
	for i := 255; i < 512; i++ {
		e[i] = e[i-255]
	}
	return
}()

func gfMul(a, b byte) byte {
	if a == 0 || b == 0 {
		return 0
	}
	return gfExp[int(gfLog[a])+int(gfLog[b])]
}

// rsRemainder is the n Reed-Solomon codewords for data.
func rsRemainder(data []byte, n int) []byte {
	// generator: prod (x - a^i), i < n; coefficients high to low, leading 1 dropped
	gen := make([]byte, n)
	gen[n-1] = 1
	root := byte(1)
	for range n {
		for j := range n {
			gen[j] = gfMul(gen[j], root)
			if j+1 < n {
				gen[j] ^= gen[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	res := make([]byte, n)
	for _, b := range data {
		f := b ^ res[0]
		copy(res, res[1:])
		res[n-1] = 0
		for j := range n {
			res[j] ^= gfMul(gen[j], f)
		}
	}
	return res
}

// qrTerminal draws q with half blocks, two module rows per line, dark
// modules black on a white field (ANSI colors, so it scans on a dark
// terminal too) inside a 4-module quiet zone.
func qrTerminal(q *qrCode) string {
	const quiet = 4
	n := q.size + 2*quiet
	dark := func(x, y int) bool {
		x, y = x-quiet, y-quiet
		return x >= 0 && y >= 0 && x < q.size && y < q.size && q.mod[y][x]
	}
	var b strings.Builder
	for y := 0; y < n; y += 2 {
		b.WriteString("\x1b[30;107m")
		for x := range n {
			top, bot := dark(x, y), y+1 < n && dark(x, y+1)
			switch {
			case top && bot:
				b.WriteString("█")
			case top:
				b.WriteString("▀")
			case bot:
				b.WriteString("▄")
			default:
				b.WriteByte(' ')
			}
		}
		b.WriteString("\x1b[0m\n")
	}
	return b.String()
}
