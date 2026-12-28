package shell

import (
	"math"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"
	"time"
)

var readAt = time.Date(2026, 12, 28, 11, 30, 59, 0, time.UTC)

func TestPlaceLine(t *testing.T) {
	berlin := time.FixedZone("CET", 3600)
	for _, c := range []struct {
		name   string
		p      Position
		exact  string
		approx string
	}{
		{"berlin", Position{52.52, 13.405, 12, readAt}, "52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z", "52.52, 13.40 ±1 km, 2026-12-28T11:30Z"},
		{"five decimals at most", Position{52.5200066, 13.4049540, 11.2, readAt}, "52.52001, 13.40495 ±12 m, 2026-12-28T11:30Z", "52.52, 13.40 ±1 km, 2026-12-28T11:30Z"},
		{"south west", Position{-33.44889, -70.66927, 5, readAt}, "-33.44889, -70.66927 ±5 m, 2026-12-28T11:30Z", "-33.45, -70.67 ±1 km, 2026-12-28T11:30Z"},
		{"north pole, date line", Position{90, 180, 3, readAt}, "90.00000, 180.00000 ±3 m, 2026-12-28T11:30Z", "90.00, 180.00 ±1 km, 2026-12-28T11:30Z"},
		{"south pole, date line", Position{-90, -180, 3, readAt}, "-90.00000, -180.00000 ±3 m, 2026-12-28T11:30Z", "-90.00, -180.00 ±1 km, 2026-12-28T11:30Z"},
		{"rounds up to the date line", Position{89.999999, 179.999999, 3, readAt}, "90.00000, 180.00000 ±3 m, 2026-12-28T11:30Z", "90.00, 180.00 ±1 km, 2026-12-28T11:30Z"},
		{"no negative zero", Position{-0.000001, -0.004, 3, readAt}, "0.00000, -0.00400 ±3 m, 2026-12-28T11:30Z", "0.00, 0.00 ±1 km, 2026-12-28T11:30Z"},
		{"accuracy rounds up, never zero", Position{1, 2, 0, readAt}, "1.00000, 2.00000 ±1 m, 2026-12-28T11:30Z", "1.00, 2.00 ±1 km, 2026-12-28T11:30Z"},
		{"poor accuracy", Position{1, 2, 2400.1, readAt}, "1.00000, 2.00000 ±2401 m, 2026-12-28T11:30Z", "1.00, 2.00 ±4 km, 2026-12-28T11:30Z"},
		{"time in UTC", Position{1, 2, 9, readAt.In(berlin)}, "1.00000, 2.00000 ±9 m, 2026-12-28T11:30Z", "1.00, 2.00 ±1 km, 2026-12-28T11:30Z"},
	} {
		for approx, want := range map[bool]string{false: c.exact, true: c.approx} {
			l := newPlaceLine(c.p, approx)
			want = "[location: " + want + "]"
			if got := l.String(); got != want {
				t.Errorf("%s, approx %v: %q, want %q", c.name, approx, got, want)
			}
			if back, ok := parsePlace(want); !ok || back != l {
				t.Errorf("%s: %q reads back as %+v, %v; want %+v", c.name, want, back, ok, l)
			}
		}
	}
}

// The approximate form says no more than the hundredth of a degree: every
// place that rounds to it gives the same line, and the real place is inside
// the accuracy it claims.
func TestApproximateLeaksNothing(t *testing.T) {
	shape := regexp.MustCompile(`^\[location: -?\d{1,2}\.\d\d, -?\d{1,3}\.\d\d ±\d+ km, 2026-12-28T11:30Z\]$`)
	r := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		lat, lon := math.Round(r.Float64()*17800-8900)/100, math.Round(r.Float64()*35800-17900)/100
		acc := 1 + r.Float64()*3000
		mid := newPlaceLine(Position{lat, lon, acc, readAt}, true)
		p := Position{lat + (r.Float64()-0.5)*0.00999, lon + (r.Float64()-0.5)*0.00999, acc, readAt}
		l := newPlaceLine(p, true)
		if l.String() != mid.String() || !shape.MatchString(l.String()) {
			t.Fatalf("%+v: %q, the middle of its square %q", p, l, mid)
		}
		if strings.Contains(l.mapURL(), degrees(p.Lat, 5)) || strings.Contains(l.mapURL(), degrees(p.Lon, 5)) {
			t.Fatalf("the map address of %+v is exact: %s", p, l.mapURL())
		}
		dy := (p.Lat - lat) * 111320
		dx := (p.Lon - lon) * 111320 * math.Cos(lat*math.Pi/180)
		if off := math.Hypot(dx, dy) + p.Acc; off > float64(l.acc)*1000 {
			t.Fatalf("%+v is up to %.0f m off, the line says ±%d km", p, off, l.acc)
		}
	}
}

func TestParsePlaceStrict(t *testing.T) {
	good := "[location: 52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z]"
	if _, ok := parsePlace(good); !ok {
		t.Fatal("the documented line is no place")
	}
	for _, s := range []string{
		"", "[location: ]", "[location: , , ]", "location: 52.52000, 13.40500 ±12 m, 2026-12-28T11:30Z",
		" " + good, good + " ", good + "]", good[:len(good)-1],
		strings.Replace(good, "52.52000", "52,52000", 1), strings.Replace(good, "52.52000", "52.52", 1),
		strings.Replace(good, "52.52000", "91.00000", 1), strings.Replace(good, "13.40500", "181.00000", 1),
		strings.Replace(good, "52.52000", "NaN", 1), strings.Replace(good, "52.52000", "+Inf", 1), strings.Replace(good, "52.52000", "0x1p-2", 1),
		strings.Replace(good, "52.52000", "-0.00000", 1), strings.Replace(good, "±12 m", "±0 m", 1), strings.Replace(good, "±12 m", "±-1 m", 1),
		strings.Replace(good, "±12 m", "±12 ft", 1), strings.Replace(good, "±12 m", "±012 m", 1), strings.Replace(good, "±12 m", "", 1),
		strings.Replace(good, "11:30Z", "25:30Z", 1), strings.Replace(good, "Z]", "+01:00]", 1),
		strings.Replace(good, "13.40500", "13.40500#@evil.example", 1),
	} {
		if l, ok := parsePlace(s); ok {
			t.Errorf("%q is a place: %+v", s, l)
		}
	}
}

func TestSplitPlace(t *testing.T) {
	const line, img = "[location: 52.52, 13.41 ±1 km, 2026-12-28T11:30Z]", "[image: .cs/uploads/img-1-ab.png]"
	for _, c := range []struct {
		text, rest string
		ok         bool
	}{
		{line, "", true},
		{"here\n" + line, "here", true},
		{"two\nlines\n" + line, "two\nlines", true},
		{"here\n" + line + "\n" + img, "here\n" + img, true},
		{line + "\n" + img, img, true},
		{"here " + line, "here " + line, false},
		{line + "\nand more", line + "\nand more", false},
		{"no place", "no place", false},
		{"", "", false},
		{img, img, false},
	} {
		if rest, _, ok := splitPlace(c.text); rest != c.rest || ok != c.ok {
			t.Errorf("splitPlace(%q) = %q, %v; want %q, %v", c.text, rest, ok, c.rest, c.ok)
		}
	}
	l, _ := parsePlace(line)
	for text, want := range map[string]string{"": line, " \n": line, "here": "here\n" + line, "here\n\n": "here\n" + line} {
		if got := withPlace(text, l); got != want {
			t.Errorf("withPlace(%q) = %q, want %q", text, got, want)
		}
	}
	if got, want := l.mapURL(), "https://www.openstreetmap.org/?mlat=52.52&mlon=13.41#map=12/52.52/13.41"; got != want || !CanOpen(got) {
		t.Errorf("map address %q, want %q", got, want)
	}
}
