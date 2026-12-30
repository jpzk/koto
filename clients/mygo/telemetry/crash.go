package telemetry

// crash.go: the crash of the client, as the kind of the panic and its stack.
// The message of a panic can quote data, so it is looked at for the kind and
// goes nowhere.

import (
	"encoding/json"
	"errors"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxStack    = 40
	maxFrameLen = 160
)

var panics = []string{"PANIC_NIL", "PANIC_INDEX", "PANIC_MAP", "PANIC_TYPE", "PANIC_OTHER"}

func isPanic(kind string) bool { return slices.Contains(panics, kind) }

func panicKind(v any) string {
	err, ok := v.(runtime.Error)
	if !ok {
		return "PANIC_OTHER"
	}
	if t := (*runtime.TypeAssertionError)(nil); errors.As(err, &t) {
		return "PANIC_TYPE"
	}
	switch s := err.Error(); {
	case strings.Contains(s, "nil pointer"):
		return "PANIC_NIL"
	case strings.Contains(s, "out of range"):
		return "PANIC_INDEX"
	case strings.Contains(s, "nil map"):
		return "PANIC_MAP"
	}
	return "PANIC_OTHER"
}

// frameRE is what a frame of the stack may be, as protocol/clientcheck has it:
// a function of our client, its toolkit or the standard library, the base name
// of a Go file and the line. Anything else is "other".
var frameRE = regexp.MustCompile(`^(main|runtime|sync|time|context|strings|bytes|sort|slices|maps|strconv|fmt|io|errors|reflect|image|math|net|os|syscall|unicode|encoding|internal|koto/clients/mygo|github\.com/egoist/mygo)` +
	`(/[a-z0-9_]+){0,6}\.[A-Za-z0-9_.()*\[\]]{1,100} [a-z0-9_]{1,40}\.(go|s):[0-9]{1,6}$`)

func cleanStack(st []string) []string {
	out := make([]string, 0, min(len(st), maxStack))
	for _, l := range st[:min(len(st), maxStack)] {
		if len(l) > maxFrameLen || !frameRE.MatchString(l) {
			l = "other"
		}
		out = append(out, l)
	}
	return out
}

// stack is the stack below the panic that is under way, innermost first.
func stack() []string {
	pcs := make([]uintptr, 128)
	fs := runtime.CallersFrames(pcs[:runtime.Callers(1, pcs)])
	var all []string
	from := 0
	for {
		f, more := fs.Next()
		file := f.File[strings.LastIndexAny(f.File, `/\`)+1:]
		if f.Function == "runtime.gopanic" {
			from = len(all) + 1
		}
		all = append(all, f.Function+" "+file+":"+strconv.Itoa(f.Line))
		if !more {
			break
		}
	}
	all = all[from:]
	// What the runtime does between the fault and the panic says nothing.
	for len(all) > 1 && strings.HasPrefix(all[0], "runtime.") {
		all = all[1:]
	}
	return cleanStack(all)
}

// Catch is deferred around what the client does. A panic is kept for the next
// start and goes on. The first one of a run counts.
func (c *Collector) Catch() {
	if c == nil {
		return // the panic goes on as if nobody had looked
	}
	v := recover()
	if v == nil {
		return
	}
	c.crash(panicKind(v), stack())
	panic(v)
}

func (c *Collector) crash(kind string, st []string) {
	// The panic may have come out of a method of c, with a lock held by it, so
	// this must not wait for one for ever.
	if !soon(&c.mu) {
		return
	}
	again := c.crashed
	if !again {
		c.crashed = true
		c.giveEvents([]event{{Kind: kind, Count: 1, Stack: st}})
	}
	c.mu.Unlock()
	if !again && soon(&c.io) {
		defer c.io.Unlock()
		c.save()
	}
}

// soon takes l if it is free within a moment: a batch under way may hold it.
func soon(l *sync.Mutex) bool {
	for range 20 {
		if l.TryLock() {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// Save keeps the events for the next start: the page is about to go.
func (c *Collector) Save() {
	if c == nil {
		return
	}
	c.io.Lock()
	defer c.io.Unlock()
	c.save()
}

// save has io held.
func (c *Collector) save() {
	c.mu.Lock()
	if c.opt.Keep == nil || c.off {
		c.mu.Unlock()
		return
	}
	evs := c.takeEvents()
	c.giveEvents(evs)
	c.mu.Unlock()
	if b, err := json.Marshal(evs); err == nil && len(evs) > 0 {
		c.opt.Keep.Set(keepKey, string(b))
		c.kept = true
	}
}

// load takes what the last run kept, once. It stays there until it is sent.
func (c *Collector) load() {
	c.io.Lock()
	defer c.io.Unlock()
	if c.opt.Keep == nil || c.loaded {
		return
	}
	c.loaded = true
	s, _ := c.opt.Keep.Get(keepKey)
	if s == "" {
		return
	}
	c.kept = true
	var evs []event
	if len(s) > 64<<10 || json.Unmarshal([]byte(s), &evs) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.giveEvents(evs)
}

// forget empties the Keep: what was in it has been sent.
func (c *Collector) forget() {
	c.io.Lock()
	defer c.io.Unlock()
	c.mu.Lock()
	crashed := c.crashed // after that batch was taken: it is still to be told
	c.mu.Unlock()
	if c.kept && !crashed {
		c.kept = false
		c.opt.Keep.Set(keepKey, "")
	}
}
