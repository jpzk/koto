// Package qrscan reads a QR code in a camera picture. Safari has no
// BarcodeDetector, so it is done here, in Go, on every browser.
//
// What the camera sees is hostile input: the size of a picture and the number
// of finder patterns in it are limited, which bounds the work, and a decoder
// that panics has read nothing.
package qrscan

import (
	"errors"

	"github.com/makiuchi-d/gozxing"
	"github.com/makiuchi-d/gozxing/qrcode/decoder"
	"github.com/makiuchi-d/gozxing/qrcode/detector"
)

const (
	// MaxSide is the largest width and height of a picture that is read.
	MaxSide = 640
	// MaxText is the longest text that is returned; a longer one is cut, so
	// that it is still seen to be a code, and none of ours.
	MaxText = 1024
	// maxFinders is the most finder patterns a picture may seem to have. A
	// code has three, its data may look like a few more. Every three of them
	// are compared, so a wall of them would take minutes.
	maxFinders = 32
	// rowStep is how many rows apart finder patterns are looked for. Their
	// middle is three modules high.
	rowStep = 3
)

var errNoCode = errors.New("no code")

// Decode returns the text of the QR code in a picture of w by h gray values,
// row by row. ok is false when there is none that can be read.
func Decode(pix []byte, w, h int) (text string, ok bool) {
	if w <= 0 || h <= 0 || w > MaxSide || h > MaxSide || len(pix) != w*h {
		return "", false
	}
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	text, err := read(pix, w, h)
	if err != nil {
		return "", false
	}
	return text[:min(len(text), MaxText)], true
}

// read does what the library's QRCodeReader does, with two differences for a
// phone that is held still, which shows the same picture over and over: all
// finder patterns are looked at, not the first three that data may look like,
// and a code that cannot be read by its alignment pattern, which data looks
// like as well, is read without.
func read(pix []byte, w, h int) (string, error) {
	src, err := gozxing.NewPlanarYUVLuminanceSource(pix, w, h, 0, 0, w, h, false)
	if err != nil {
		return "", err
	}
	bits, err := gozxing.NewHybridBinarizer(src).GetBlackMatrix()
	if err != nil {
		return "", err
	}
	info, err := finders(bits)
	if err != nil {
		return "", err
	}
	found, err := detector.NewDetector(bits).ProcessFinderPatternInfo(info)
	if err != nil {
		return "", err
	}
	dec, n := decoder.NewDecoder(), found.GetBits().GetWidth()
	r, err := dec.Decode(found.GetBits(), nil)
	if err != nil {
		plain := detector.Detector_createTransform(info.GetTopLeft(), info.GetTopRight(), info.GetBottomLeft(), nil, n)
		grid, gerr := detector.Detector_sampleGrid(bits, plain, n)
		if gerr != nil {
			return "", gerr
		}
		if r, err = dec.Decode(grid, nil); err != nil {
			return "", err
		}
	}
	return r.GetText(), nil
}

// finders returns the three finder patterns of the code in bits. It looks for
// runs of dark, light, dark, light, dark in the proportions 1:1:3:1:1; the
// library checks each across and along, and picks the three that fit best.
func finders(bits *gozxing.BitMatrix) (*detector.FinderPatternInfo, error) {
	f := detector.NewFinderPatternFinder(bits, nil)
	w := bits.GetWidth()
	run := make([]int, 5) // lengths, the last is dark while k is 4
	for y := rowStep - 1; y < bits.GetHeight(); y += rowStep {
		detector.FinderPatternFinder_ClearCounts(run)
		k := 0
		for x := 0; x <= w; x++ {
			if dark := x < w && bits.Get(x, y); dark == (k%2 == 0) {
				run[k]++
				continue
			}
			if k < 4 {
				if k > 0 || run[0] > 0 { // not the light before the first dark
					k++
					run[k]++
				}
				continue
			}
			if detector.FinderPatternFinder_foundPatternCross(run) && f.HandlePossibleCenter(run, y, x) &&
				len(f.GetPossibleCenters()) > maxFinders {
				return nil, errNoCode
			}
			detector.FinderPatternFinder_ShiftCounts2(run) // the last three are the next one's first
			k = 3
		}
	}
	best, none := f.SelectBestPatterns()
	if none != nil {
		return nil, none
	}
	bl, tl, tr := gozxing.ResultPoint_OrderBestPatterns(best[0], best[1], best[2])
	return detector.NewFinderPatternInfo(bl.(*detector.FinderPattern), tl.(*detector.FinderPattern), tr.(*detector.FinderPattern)), nil
}

// Gray turns RGBA pixels, as a canvas gives them, into gray values in dst,
// which is grown when it is too small.
func Gray(dst, rgba []byte) []byte {
	n := len(rgba) / 4
	if cap(dst) < n {
		dst = make([]byte, n)
	}
	dst = dst[:n]
	for i := range dst {
		p := rgba[4*i : 4*i+3 : 4*i+3]
		dst[i] = byte((uint(p[0])*77 + uint(p[1])*150 + uint(p[2])*29) >> 8)
	}
	return dst
}
