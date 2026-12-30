package shell

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// location.go: a place as it stands in a message. It is one line of plain
// text at the end, so that every agent and every client can read it:
//
//	[location: 52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z]
//
// Latitude, longitude (WGS84, degrees, a dot in every locale), how far off
// it may be, when it was read (UTC). The approximate form has two decimals
// and whole kilometres: [location: 52.52, 13.40 ±1 km, 2026-12-28T11:30Z].

// Position is what the device says about where it is. Altitude, speed and
// heading are left out on purpose.
type Position struct {
	Lat, Lon float64   // degrees, WGS84
	Acc      float64   // metres it may be off
	At       time.Time // when it was read
}

// valid: a place on earth, with an accuracy.
func (p Position) valid() bool {
	return p.Lat >= -90 && p.Lat <= 90 && p.Lon >= -180 && p.Lon <= 180 && p.Acc >= 0 && p.Acc <= maxAcc && !p.At.IsZero()
}

// maxAcc is half the way around the earth, in metres.
const maxAcc = 20_100_000

// roundOff is how far, in metres, rounding to two decimals moves a place at
// most: half a hundredth of a degree both ways, at the equator.
const roundOff = 790

const (
	placeHead  = "[location: "
	placeStamp = "2006-01-02T15:04Z"
)

// placeLine is a place as it is sent: what it does not hold cannot leak.
type placeLine struct {
	lat, lon string
	acc      int  // metres, or kilometres if approx
	approx   bool // rounded to about a kilometre
	at       time.Time
}

func newPlaceLine(p Position, approx bool) placeLine {
	l := placeLine{approx: approx, at: p.At.UTC().Truncate(time.Minute)}
	if approx {
		l.lat, l.lon = degrees(p.Lat, 2), degrees(p.Lon, 2)
		l.acc = int(math.Ceil((p.Acc + roundOff) / 1000))
		return l
	}
	l.lat, l.lon = degrees(p.Lat, 5), degrees(p.Lon, 5)
	l.acc = max(1, int(math.Ceil(p.Acc)))
	return l
}

// degrees has a fixed number of decimals and no negative zero.
func degrees(v float64, decimals int) string {
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	if strings.Trim(s, "-0.") == "" {
		s = strings.TrimPrefix(s, "-")
	}
	return s
}

// where is the place without its time: "52.52000, 13.40500 ±12 m".
func (l placeLine) where() string {
	unit := " m"
	if l.approx {
		unit = " km"
	}
	return l.lat + ", " + l.lon + " ±" + strconv.Itoa(l.acc) + unit
}

// String is the line of the message.
func (l placeLine) String() string {
	return placeHead + l.where() + ", " + l.at.Format(placeStamp) + "]"
}

// mapURL is the place on OpenStreetMap, made from its numbers only.
func (l placeLine) mapURL() string {
	zoom := "16"
	if l.approx {
		zoom = "12"
	}
	return "https://www.openstreetmap.org/?mlat=" + l.lat + "&mlon=" + l.lon + "#map=" + zoom + "/" + l.lat + "/" + l.lon
}

// parsePlace reads the line back. Only what String writes is a place.
func parsePlace(line string) (placeLine, bool) {
	s, ok := strings.CutPrefix(line, placeHead)
	parts := strings.Split(strings.TrimSuffix(s, "]"), ", ")
	if !ok || len(line) > 100 || len(parts) != 3 {
		return placeLine{}, false
	}
	lon, acc, _ := strings.Cut(parts[1], " ±")
	n, unit, _ := strings.Cut(acc, " ")
	p := Position{Acc: 1}
	var errs [4]error
	p.Lat, errs[0] = strconv.ParseFloat(parts[0], 64)
	p.Lon, errs[1] = strconv.ParseFloat(lon, 64)
	p.At, errs[2] = time.Parse(placeStamp, parts[2])
	k, err := strconv.Atoi(n)
	errs[3] = err
	for _, err := range errs {
		if err != nil {
			return placeLine{}, false
		}
	}
	if !p.valid() || k < 1 || k > maxAcc {
		return placeLine{}, false
	}
	l := newPlaceLine(p, unit == "km")
	l.acc = k
	return l, l.String() == line
}

// withPlace puts the line behind the text of a message.
func withPlace(text string, l placeLine) string {
	if text = strings.TrimRight(text, " \t\r\n"); text == "" {
		return l.String()
	}
	return text + "\n" + l.String()
}

// splitPlace takes the place off the end of a user's message. The daemon
// adds its "[image: ..]" line behind it, which stays with the text.
func splitPlace(text string) (rest string, l placeLine, ok bool) {
	body, marker := text, ""
	if i := strings.LastIndexByte(text, '\n'); i >= 0 && (strings.HasPrefix(text[i+1:], "[image: .cs/uploads/") || strings.HasPrefix(text[i+1:], "[video not delivered: ")) {
		body, marker = text[:i], text[i+1:]
	}
	i := strings.LastIndexByte(body, '\n')
	if l, ok = parsePlace(body[i+1:]); !ok {
		return text, l, false
	}
	rest = body[:max(i, 0)]
	if rest != "" && marker != "" {
		rest += "\n"
	}
	return rest + marker, l, true
}
