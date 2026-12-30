// Package clientcheck is what a batch of client telemetry (rpc ClientTelemetry,
// #288) may be. koto-web checks it before it logs or forwards one, and the
// daemon before it records one: both take it for untrusted.
//
//   - names: every name is an enum of koto.proto; an unknown one refuses the
//     batch.
//   - text: there is none. The two strings are the version and the frames of a
//     crash's stack (function, Go file, line), each held to a grammar.
//   - bounds: entries, drawn frames, repeats and stack depth, and every number.
package clientcheck

import (
	"math"
	"regexp"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"

	"koto-protocol/pb"
)

const (
	MaxRows     = 64    // ClientFrames, and ClientTiming
	MaxEvents   = 32    // ClientEvent
	MaxStack    = 40    // frames of one crash
	MaxFrameLen = 160   // bytes of one of them
	MaxFrames   = 20000 // drawn frames in a batch: a minute at 240 Hz and some
	MaxCount    = 1e6   // repeats of one event, collections, dropped events
	MaxMS       = 600e3 // a time: ten minutes
	MaxBytes    = 1 << 40
)

// FrameBounds are the upper borders in ms of ClientFrames.count; 8, 16 and 50
// are the targets of #287. The client counts in the same ones.
var FrameBounds = []float64{1, 2, 4, 8, 16, 33, 50, 100, 250}

var (
	versionRE = regexp.MustCompile(`^(dev|[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3})$`)
	// A frame of our client, its toolkit or the standard library:
	// "koto/clients/mygo/shell.(*App).View shell.go:12". Anything else has to
	// come as "other".
	frameRE = regexp.MustCompile(`^(main|runtime|sync|time|context|strings|bytes|sort|slices|maps|strconv|fmt|io|errors|reflect|image|math|net|os|syscall|unicode|encoding|internal|koto/clients/mygo|github\.com/egoist/mygo)` +
		`(/[a-z0-9_]+){0,6}\.[A-Za-z0-9_.()*\[\]]{1,100} [a-z0-9_]{1,40}\.(go|s):[0-9]{1,6}$`)
)

// Check is why the batch is refused, one of a few fixed words, or "" if it is not.
func Check(r *pb.ClientTelemetryReq) string {
	i := r.GetClient()
	if i == nil {
		return "client"
	}
	for _, e := range []Enum{i.GetKind(), i.GetPlatform(), i.GetLayout()} {
		if !known(e) {
			return "name"
		}
	}
	if i.GetRefresh() != 0 && !known(i.GetRefresh()) {
		return "name"
	}
	if !versionRE.MatchString(i.GetVersion()) {
		return "version"
	}
	if len(r.GetFrames()) > MaxRows || len(r.GetTimings()) > MaxRows || len(r.GetEvents()) > MaxEvents || r.GetDropped() > MaxCount {
		return "count"
	}
	frames := 0
	for _, f := range r.GetFrames() {
		if !known(f.GetDoing()) || !known(f.GetChat()) {
			return "name"
		}
		if len(f.GetCount()) != len(FrameBounds)+1 || len(f.GetSumMs()) != len(f.GetCount()) || !in(f.GetWorstMs(), MaxMS) {
			return "value"
		}
		for b, n := range f.GetCount() {
			if n > MaxFrames {
				return "count"
			}
			frames += int(n)
			if _, ok := Mean(b, n, f.GetSumMs()[b]); !ok {
				return "value"
			}
		}
	}
	if frames > MaxFrames {
		return "count"
	}
	for _, t := range r.GetTimings() {
		if !known(t.GetWhat()) {
			return "name"
		}
		limit := float64(MaxMS)
		switch t.GetWhat() {
		case pb.ClientTiming_HEAP:
			limit = MaxBytes
		case pb.ClientTiming_GC_RUNS:
			limit = MaxCount
		}
		if !in(t.GetValue(), limit) {
			return "value"
		}
	}
	for _, e := range r.GetEvents() {
		if !known(e.GetKind()) {
			return "name"
		}
		if e.GetCount() < 1 || e.GetCount() > MaxCount || len(e.GetStack()) > MaxStack {
			return "count"
		}
		if len(e.GetStack()) > 0 && Level(e.GetKind()) != "crash" {
			return "stack"
		}
		for _, l := range e.GetStack() {
			if l != "other" && (len(l) > MaxFrameLen || !frameRE.MatchString(l)) {
				return "stack"
			}
		}
	}
	return ""
}

func in(v, limit float64) bool { return v >= 0 && v <= limit } // false for NaN

// Mean is the mean time of the n frames of bucket b, which has to be
// one that belongs there. Borders are inclusive above, as OTel's.
func Mean(b int, n uint32, sum float64) (float64, bool) {
	if n == 0 {
		return 0, sum == 0
	}
	lo, hi := 0.0, float64(MaxMS)
	if b > 0 {
		lo = FrameBounds[b-1]
	}
	if b < len(FrameBounds) {
		hi = FrameBounds[b]
	}
	// A sum of many floats is off in the last digits.
	const slack = 1e-6
	m := sum / float64(n)
	if sum < 0 || !(m >= lo-slack && m <= hi+slack) {
		return 0, false
	}
	if b > 0 && m <= lo {
		m = math.Nextafter(lo, hi)
	}
	return math.Min(m, hi), true
}

// Enum is an enum of koto.proto.
type Enum interface {
	Descriptor() protoreflect.EnumDescriptor
	Number() protoreflect.EnumNumber
}

// known: e is in koto.proto, and set.
func known(e Enum) bool {
	return e.Number() != 0 && e.Descriptor().Values().ByNumber(e.Number()) != nil
}

// Name is an enum value as a label: "UNDER_100" is "under_100".
func Name(e Enum) string {
	if v := e.Descriptor().Values().ByNumber(e.Number()); v != nil && e.Number() != 0 {
		return strings.ToLower(string(v.Name()))
	}
	return "unknown"
}

// Level is error, warn or crash, by the ranges of ClientEvent.Kind.
func Level(k pb.ClientEvent_Kind) string {
	switch {
	case k >= pb.ClientEvent_PANIC_NIL:
		return "crash"
	case k >= pb.ClientEvent_LINK_LOST:
		return "warn"
	}
	return "error"
}
