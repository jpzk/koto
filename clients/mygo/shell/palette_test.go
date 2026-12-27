package shell

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

// luminance is the WCAG 2.x relative luminance of an opaque colour.
func luminance(c ui.Color) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.R) + 0.7152*lin(c.G) + 0.0722*lin(c.B)
}

// over composites fg (straight alpha) onto an opaque bg.
func over(fg, bg ui.Color) ui.Color {
	a := float64(fg.A) / 255
	mix := func(f, b uint8) uint8 { return uint8(math.Round(float64(f)*a + float64(b)*(1-a))) }
	return ui.RGB(mix(fg.R, bg.R), mix(fg.G, bg.G), mix(fg.B, bg.B))
}

// contrast is the WCAG contrast ratio of fg on an opaque bg.
func contrast(fg, bg ui.Color) float64 {
	l1, l2 := luminance(over(fg, bg)), luminance(bg)
	if l1 < l2 {
		l1, l2 = l2, l1
	}
	return (l1 + 0.05) / (l2 + 0.05)
}

func TestContrastKnownValues(t *testing.T) {
	if r := contrast(ui.RGB(0, 0, 0), ui.RGB(255, 255, 255)); math.Abs(r-21) > 1e-9 {
		t.Fatalf("black on white = %.3f, want 21", r)
	}
	if r := contrast(ui.Hex("#777777"), ui.RGB(255, 255, 255)); math.Abs(r-4.48) > 0.01 {
		t.Fatalf("#777 on white = %.3f, want 4.48", r)
	}
}

// TestPaletteContrast: ink on every accent fill, body and muted text on
// every page surface, and each accent used as text on the page all meet
// WCAG AA for normal text (4.5:1); ink-muted on a fill meets AA large
// text (3:1). The log lists every ratio.
func TestPaletteContrast(t *testing.T) {
	// aa is WCAG AA for normal text. Ink-muted (rgba 20 20 20 / .68, the
	// operator's secondary text on a fill) is held to AA large text (3:1):
	// on blue, coral and the grey fill it is below 4.5:1, so it is for
	// secondary labels only, never body copy.
	const aa, aaLarge = 4.5, 3.0
	type pair struct {
		name   string
		fg, bg ui.Color
		min    float64
	}
	accents := []struct {
		name string
		c    ui.Color
	}{
		{"lavender", colLavender}, {"green", colGreen}, {"amber", colAmber},
		{"blue", colBlue}, {"coral", colCoral}, {"mint", colMint}, {"muted", colMuted},
	}
	surfaces := []struct {
		name string
		c    ui.Color
	}{
		{"bg #0F0F0F", colBg}, {"panel #161616", colPanel}, {"surface #1A1A1A", colSurface}, {"raised #202020", colRaised},
	}
	var pairs []pair
	for _, a := range accents {
		pairs = append(pairs, pair{"ink on " + a.name, colInk, a.c, aa})
		pairs = append(pairs, pair{"ink-muted on " + a.name, colInkMuted, a.c, aaLarge})
	}
	for _, s := range surfaces {
		pairs = append(pairs, pair{"text #ECECEC on " + s.name, colText, s.c, aa})
		pairs = append(pairs, pair{"muted #8B8B8B on " + s.name, colMuted, s.c, aa})
		for _, a := range accents[:6] {
			pairs = append(pairs, pair{a.name + " text on " + s.name, a.c, s.c, aa})
		}
	}
	for _, p := range pairs {
		r := contrast(p.fg, p.bg)
		t.Logf("%-32s %5.2f:1 (min %.1f)", p.name, r, p.min)
		if r < p.min {
			t.Errorf("%s = %.2f:1, want >= %.1f:1", p.name, r, p.min)
		}
	}
	if theme.AccentText != colInk || theme.Accent != colLavender || theme.Success != colGreen ||
		theme.Warning != colAmber || theme.Danger != colCoral || theme.Background != colBg {
		t.Errorf("koTheme does not use the palette")
	}
}

// TestHexOnlyInThemeBlock: the palette block in desk.go is the only place
// in the shell that spells a hex colour.
func TestHexOnlyInThemeBlock(t *testing.T) {
	hex := regexp.MustCompile(`Hex\("#`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if !hex.MatchString(line) {
				continue
			}
			if f != "desk.go" || !strings.HasPrefix(strings.TrimSpace(line), "col") {
				t.Errorf("%s:%d: hex colour outside the theme block: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
