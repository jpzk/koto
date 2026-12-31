package voice

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestLongRecording cuts a real recording as the client does and writes the
// pieces, for a run with the real speech model (docs/voice.md, "Measured"):
//
//	KOTO_VOICE_LONG=<16 kHz mono wav> KOTO_VOICE_PIECES=<dir>
//
// Each file is named after the time at which the piece is there, in ms.
func TestLongRecording(t *testing.T) {
	wav, dir := os.Getenv("KOTO_VOICE_LONG"), os.Getenv("KOTO_VOICE_PIECES")
	if wav == "" || dir == "" {
		t.Skip("set KOTO_VOICE_LONG and KOTO_VOICE_PIECES")
	}
	b, err := os.ReadFile(wav)
	if err != nil {
		t.Fatal(err)
	}
	_, data, ok := bytes.Cut(b, []byte("data"))
	if !ok {
		t.Fatal("no samples")
	}
	s := decode(data[4:])
	r, _ := NewRecording(Rate)
	n := 0
	keep := func(pcm []byte) {
		n++
		t.Logf("piece %d: %.2f s, there after %.2f s", n, secsOf(pcm), r.Len().Seconds())
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d-%06d.pcm", n, r.Len().Milliseconds())), pcm, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for len(s) > 0 && !r.Full() {
		m := min(2048, len(s))
		r.Add(s[:m])
		s = s[m:]
		for pcm, ok := r.Cut(); ok; pcm, ok = r.Cut() {
			keep(pcm)
		}
	}
	pcm, err := r.Rest()
	if errors.Is(err, ErrSilent) { // after the last cut nobody speaks: the client sends nothing
		t.Logf("after the last piece: %v", err)
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	keep(pcm)
}
