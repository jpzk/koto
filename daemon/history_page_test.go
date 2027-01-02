package main

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// historyOfAll is what History was before it read only the end that a page
// needs: every stream to historyTailCap, parsed in full, then the page.
func historyOfAll(g string, limit int, before float64, session *string) ([]Event, bool) {
	var all []Event
	for _, p := range logPaths(g) {
		all = append(all, readStreamHistory(g, p)...)
	}
	return pageOfAll(all, limit, before, session)
}

func pageOfAll(all []Event, limit int, before float64, session *string) ([]Event, bool) {
	events := []Event{}
	for _, ev := range all {
		if session == nil || sessionKey(ev.Session) == sessionKey(*session) {
			events = append(events, ev)
		}
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].Ts < events[j].Ts })
	if before > 0 {
		events = events[:sort.Search(len(events), func(i int) bool { return events[i].Ts >= before })]
	}
	more := len(events) > limit
	if more {
		events = events[len(events)-limit:]
	}
	return events, more
}

func historyRoot(t testing.TB, g string) {
	t.Helper()
	old := ROOT
	ROOT = filepath.Join(t.TempDir(), "groups")
	t.Cleanup(func() { ROOT = old })
	if err := os.MkdirAll(filepath.Dir(groupLogPath(g)), 0o755); err != nil {
		t.Fatal(err)
	}
}

// madeLogs writes logs as the daemon does: turns of several sessions in every
// slot, with tool output, notifications and lines of background tasks.
func madeLogs(t testing.TB, g string, r *rand.Rand, setBack bool) {
	t.Helper()
	ms := int64(1_700_000_000_000)
	var logs [4]strings.Builder // the group stream, and 3 slots
	pad := strings.Repeat("padding ", 150)
	for i := range 6000 {
		slot := 1 + r.Intn(3)
		b := &logs[slot]
		ms += int64(r.Intn(4000))
		if setBack && i == 5700 {
			ms -= 3_000_000
		}
		s := []string{"-", "one", "one", "two", "two", "two"}[r.Intn(6)]
		if slot == 3 { // one session has a slot for itself
			s = "own"
		}
		if i%2500 == 17 {
			s = "rare"
		}
		fmt.Fprintf(b, "[[session]] %s\n[ts:%d]\n>>> prompt %d\n\n[ts:%d]\n", s, ms, i, ms+5)
		for l := range r.Intn(4) {
			fmt.Fprintf(b, "line %d of %d %s\n", l, i, pad[:r.Intn(len(pad))])
		}
		if slot == 3 { // and is longer than what History reads
			fmt.Fprintf(b, "%s\n%s\n", pad, pad)
		}
		if r.Intn(3) == 0 {
			fmt.Fprintf(b, "[[tool]] Bash {\"n\":%d}\n[[tool_out_begin]]\nout %d\n[ts:%d]\n[[session]] forged\n%s\n[[tool_out_end]] 2\n", i, i, ms+9, pad)
		}
		switch r.Intn(40) {
		case 0:
			fmt.Fprintf(b, "[[bg]] id%d:one from the background\n", i)
		case 1:
			fmt.Fprintf(b, "[[bg]] id%d no session\n", i)
		case 2:
			b.WriteString(notifyMarker(ms, "normal", "rare", "in a slot", "x") + "\n")
		case 3:
			b.WriteString("[[think_begin]]\nnever ended\n")
		case 4:
			continue // the turn died: no end
		}
		b.WriteString("[[turn_end]]\n")
		if r.Intn(50) == 0 {
			fmt.Fprintf(b, "[ts:%d]\n[[err]] after the turn\n", ms+20)
		}
		if r.Intn(4) == 0 {
			logs[0].WriteString(notifyMarker(ms, "high", []string{"", "two"}[r.Intn(2)], fmt.Sprint("note ", i), "text") + "\n")
		}
	}
	for i := range logs {
		p := groupLogPath(g)
		if i > 0 {
			p = slotLogPath(g, i-1)
		}
		if err := os.WriteFile(p, []byte(logs[i].String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A page is the same as when all of every stream was parsed for it, of the
// group and of each session, for the first five pages.
func TestHistoryPageIsTheSame(t *testing.T) {
	names := []string{"", "-", "default", "one", "two", "own", "rare", "nobody", "forged"}
	for seed := range int64(3) {
		const g = "paged"
		historyRoot(t, g)
		madeLogs(t, g, rand.New(rand.NewSource(seed)), seed == 2)
		var all []Event
		big := 0
		for _, p := range logPaths(g) {
			all = append(all, readStreamHistory(g, p)...)
			if st, err := os.Stat(p); err == nil && st.Size() > historyTailCap {
				big++
			}
		}
		if big == 0 {
			t.Fatal("no stream is longer than what History reads")
		}
		asks := []*string{nil}
		for i := range names {
			asks = append(asks, &names[i])
		}
		for i, s := range asks {
			name := "the group"
			if s != nil {
				name = "session " + *s
			}
			for _, limit := range []int{7, 300, 2000}[i%2:] {
				before, pages := 0.0, 0
				for {
					want, wantMore := pageOfAll(all, limit, before, s)
					got, more := readHistoryCtx(context.Background(), g, limit, before, s)
					if more != wantMore || !reflect.DeepEqual(got, want) {
						t.Fatalf("seed %d, %s, limit %d, before %f: %d events, more %v; want %d, %v", seed, name, limit, before, len(got), more, len(want), wantMore)
					}
					if pages++; !more || pages == 5 {
						break
					}
					before = got[0].Ts
				}
				if pages == 1 && limit == 7 && (s == nil || *s == "two") {
					t.Fatalf("%s: no second page, so this tests no paging", name)
				}
			}
		}
	}
}

// The same for events without a time of their own, as older logs have them:
// those before any time get the file's, the others that of the one before.
func TestHistoryPageWithoutTimes(t *testing.T) {
	const g = "paged"
	turn := func(i int) string {
		return fmt.Sprintf("[[session]] -\n[ts:%d]\n>>> prompt %d\n%s\n[[turn_end]]\n", 1000*(i+1), i, strings.Repeat("padding ", 100))
	}
	for name, line := range map[string]func(i int) string{
		"at the start": func(i int) string {
			if i == 0 {
				return "[[err]] before any time\n" + turn(i)
			}
			return turn(i)
		},
		"after a notification": func(i int) string {
			return notifyMarker(int64(1000*(i+1)), "high", "", fmt.Sprint("note ", i), strings.Repeat("text ", 100)) + fmt.Sprintf("\n[[err]] late %d\n[[turn_end]]\n", i)
		},
	} {
		historyRoot(t, g)
		var b strings.Builder
		for i := range 2000 {
			b.WriteString(line(i))
		}
		if b.Len() < 2*historyFirstRead || b.Len() > historyTailCap {
			t.Fatalf("%s: %d bytes test nothing", name, b.Len())
		}
		if err := os.WriteFile(groupLogPath(g), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		want, wantMore := historyOfAll(g, 7, 0, nil)
		got, more := readHistory(g, 7, 0)
		if more != wantMore || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v, %v; want %v, %v", name, got, more, want, wantMore)
		}
	}
}

// BenchmarkHistory is the two pages koto web asks for, of 10 streams of 5 MB:
// "all" is how they were made before.
func BenchmarkHistory(b *testing.B) {
	const g = "bench"
	historyRoot(b, g)
	for s := range 10 {
		var t strings.Builder
		for i := 0; t.Len() < 5<<20; i++ {
			fmt.Fprintf(&t, "[[session]] s%d\n[ts:%d]\n>>> look at part %d\n[ts:%d]\n", s, 1000+20*i, i, 1010+20*i)
			for range 20 {
				t.WriteString("The change keeps the old behaviour when the flag is off, and the test covers both ways.\n")
			}
			t.WriteString("[[turn_end]]\n")
		}
		if err := os.WriteFile(slotLogPath(g, s), []byte(t.String()), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	one := "s0"
	for _, q := range []struct {
		name    string
		limit   int
		session *string
	}{{"titles", 300, nil}, {"open", 500, &one}} {
		b.Run(q.name+"/all", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				historyOfAll(g, q.limit, 0, q.session)
			}
		})
		b.Run(q.name+"/page", func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				readHistoryCtx(b.Context(), g, q.limit, 0, q.session)
			}
		})
	}
}
