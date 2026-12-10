package main

// jobs.go — host-side observability for the guest's background jobs (cs-job).
//
// Job state lives inside workspace.img (/workspace/.cs/jobs/<id>/), which the
// host must never mount — so the daemon reads it through the guest agent's
// exec op. Reads are cached per group and refreshed:
//
//   - lazily while WatchState watchers are attached (stateWatchLoop kicks an
//     async refresh when a running group's mirror is older than
//     jobsRefreshTTL), so the TUI tree stays current without any client
//     polling the guest;
//   - immediately on a job_done ctl event (ctl.go), so completions appear on
//     the next state push instead of a TTL later;
//   - synchronously in the Jobs RPC, which is the "fresh ls" path.
//
// Each job is attributed to the chat session whose turn launched it: cs-job
// records $KOTO_SESSION (exported per turn by entrypoint.sh) into the job
// dir at mint time, normalized here to the wire form ("" = default).

import (
	"encoding/base64"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// jobsRefreshTTL bounds how stale the watched-state job mirror may get before
// stateWatchLoop kicks a background refresh. Each refresh is one guest exec
// (a tiny /bin/sh walk), paid only for running groups while watchers exist.
const jobsRefreshTTL = 3 * time.Second

// jobIDRE matches cs-job ids (mktemp XXXXXXXX basenames). Anything else is
// rejected before an id is ever spliced into a guest shell script.
var jobIDRE = regexp.MustCompile(`^[A-Za-z0-9]{1,32}$`)

// A failed refresh backs off for jobsFailBackoff before the watcher tick may
// try again. It is the guest's execCap: the agent keeps running an exec the
// daemon has stopped waiting for until that cap kills it, so retrying at the
// TTL stacked abandoned walks in an already-slow guest — about four at once,
// each making the next one slower. After jobsFailWarnAfter consecutive
// failures the streak is logged once at warn, and its end at info: a group
// whose job list cannot be read used to look exactly like a group with no
// jobs, with nothing but a debug line to tell them apart.
const (
	jobsFailBackoff   = 60 * time.Second
	jobsFailWarnAfter = 3
)

type jobsCacheEntry struct {
	jobs     []JobInfo
	at       time.Time // last SUCCESSFUL read
	failedAt time.Time // last failed read, zero after a success
	fails    int       // consecutive failures
}

var (
	jobsMu         sync.Mutex
	jobsCache      = map[string]jobsCacheEntry{}
	jobsRefreshing = map[string]bool{}
)

// jobsListScript walks the job dirs and prints one TSV line per job:
// id \t status \t rc \t session \t started \t out_size \t cmd
// cmd is last because it's the only field that may contain runs of
// arbitrary text; its tabs/newlines are squashed to spaces first.
//
// EVERY field that can reach the line is stripped of tabs and newlines,
// INCLUDING the id (audit 2026-09-11 L72). The id comes from a directory name,
// and the guest creates those: `mkdir $'abcdef\tdone\t0\t\t9\t0\tmake'` put a
// forged record on the wire whose first field still passed jobIDRE, and a name
// containing a newline produced an entire extra record with an id of the
// guest's choosing. The id is REJECTED rather than stripped — a mangled id
// names a directory that does not exist, so JobLogs and JobTail would resolve
// it to nothing — which also means the ids the daemon reports are exactly the
// ones cs-job can mint.
//
// EVERY field is read with a bound, and the size with stat rather than wc
// (audit M160). All of these files are written by the WORKER — cs-job mints the
// directory but uid 1000 owns it — and `cat` inlined whatever was there into a
// TSV line that comes back through the exec buffer, is parsed into per-group
// state, folded into the state hash and republished in every state frame. `cmd`
// was already capped at 200 bytes, which is the shape; the other four were not.
// `wc -c < file` also READS the file to count it; stat asks the inode.
//
// And the walk FORKS NOTHING PER DIRECTORY (2026-10-03). It used to run five
// command substitutions, each a `head | tr` pipeline, plus a `stat`, for every
// job dir — about eight processes per directory ever minted, and nothing
// prunes finished ones but `cs-job clean`. A goal-driven group had 653 of them;
// on a guest at load 7 a third of the walk took 72s, so every refresh hit the
// 15s exec timeout, the mirror was never filled, and the TUI showed no jobs
// for that group at all — a running one included. Fields are now read with
// bash's `read -N` (bounded, a builtin, and it ignores the delimiter so a
// newline cannot end a field early) behind a `[ -f ]` test (a FIFO named
// `status` would otherwise block the read), stripped with parameter expansion,
// and the sizes come from one `stat` per 512 VALIDATED paths, emitted as
// separate `#sz` lines the parser joins by id. Only validated paths reach
// stat, so a size line cannot carry a forged record (L72). The guest's
// /bin/sh is bash (Fedora rootfs); LC_ALL=C makes -N count bytes, as head -c
// did.
const jobsListScript = `LC_ALL=C
fld() { REPLY=; [ -f "$1" ] && read -r -N "$2" REPLY < "$1" 2>/dev/null; REPLY=${REPLY//[$'\t\n\r']/}; }
outs=()
flush() { [ ${#outs[@]} -gt 0 ] && stat --printf '#sz\t%s\t%n\n' -- "${outs[@]}" 2>/dev/null; outs=(); }
for d in /workspace/.cs/jobs/*/; do
  [ -d "$d" ] || continue
  id=${d%/}; id=${id##*/}
  case "$id" in ""|*[!A-Za-z0-9]*) continue ;; esac
  [ ${#id} -le 32 ] || continue
  fld "$d/status" 64; st=${REPLY:-unknown}
  fld "$d/rc" 64; rc=$REPLY
  fld "$d/session" 64; sess=$REPLY
  fld "$d/started" 64; start=${REPLY:-0}
  cmd=; [ -f "$d/cmd" ] && read -r -N 200 cmd < "$d/cmd" 2>/dev/null; cmd=${cmd//[$'\t\n\r']/ }
  printf '%s\t%s\t%s\t%s\t%s\t\t%s\n' "$id" "$st" "$rc" "$sess" "$start" "$cmd"
  [ -f "$d/out" ] && outs+=("$d/out")
  [ ${#outs[@]} -ge 512 ] && flush
done
flush
true`

// fcReadJobs reads the group's job dirs fresh from the guest. Only call for
// a running group — ensure() is deliberately NOT called here (observability
// must never boot a VM).
func fcReadJobs(g string) ([]JobInfo, error) {
	out, _, err := fcExec(g, jobsListScript, 15*time.Second)
	if err != nil {
		return nil, err
	}
	return parseJobsTSV(out), nil
}

// jobsMaxPerGroup bounds how many job records the daemon will carry for one
// group (audit 2026-09-11 L58). cs-job has no cap on how many jobs run at once
// (operator decision 2026-12-10; the group VM size is the resource bound), and
// a completed directory stays listable until `cs-job clean` — so a caller
// could mint jobs indefinitely and
// every one of them would be parsed, cached, hashed on each state tick,
// serialised into every List and changed WatchState frame, and copied by every
// TUI. The newest are kept, because that is what the tree shows.
const jobsMaxPerGroup = 256

// parseJobsTSV decodes jobsListScript's output. Malformed lines (and ids
// outside jobIDRE) are dropped rather than erroring — the job dir is
// agent-writable, so junk in it must degrade to "not listed", never break
// the whole mirror.
func parseJobsTSV(out string) []JobInfo {
	jobs := []JobInfo{}
	sizes := map[string]int64{}
	for _, line := range strings.Split(out, "\n") {
		if rest, ok := strings.CutPrefix(line, "#sz\t"); ok {
			// `#sz \t <bytes> \t <jobdir>/out` — the script stats only paths
			// whose id it already validated; the id is re-checked here and
			// the first size for an id wins, like the records themselves.
			n, file, ok := strings.Cut(rest, "\t")
			id := path.Base(path.Dir(file))
			if sz, err := strconv.ParseInt(n, 10, 64); ok && path.Base(file) == "out" && err == nil && jobIDRE.MatchString(id) {
				if _, dup := sizes[id]; !dup {
					sizes[id] = sz
				}
			}
			continue
		}
		f := strings.SplitN(line, "\t", 7)
		if len(f) < 7 || !jobIDRE.MatchString(f[0]) {
			continue
		}
		sess, err := normalizeSession(f[3])
		if err != nil {
			sess = "" // unattributed (pre-session job dirs) → default
		}
		started, _ := strconv.ParseInt(strings.TrimSpace(f[4]), 10, 64)
		size, _ := strconv.ParseInt(strings.TrimSpace(f[5]), 10, 64)
		// status/rc/cmd are agent-writable files rendered verbatim in the
		// TUI tree; scrub escapes/bidi here, not per client.
		jobs = append(jobs, JobInfo{
			ID: f[0], Status: sanitize(f[1]), RC: sanitize(f[2]), Session: sess,
			Started: started, OutSize: size, Cmd: sanitize(strings.TrimSpace(f[6])),
		})
	}
	// One record per id. The script cannot emit a duplicate any more (the
	// glob yields each directory once, and a name that could fake a row is
	// skipped), but this is the parser for guest-authored text and a second
	// row silently overwriting a real job's status in the tree is exactly the
	// spoof L72 describes. First wins, so a forged row cannot displace one
	// already read.
	seen := make(map[string]bool, len(jobs))
	uniq := jobs[:0]
	for _, j := range jobs {
		if seen[j.ID] {
			continue
		}
		seen[j.ID] = true
		uniq = append(uniq, j)
	}
	jobs = uniq
	for i := range jobs {
		if sz, ok := sizes[jobs[i].ID]; ok {
			jobs[i].OutSize = sz
		}
	}
	sort.Slice(jobs, func(i, j int) bool {
		if jobs[i].Started != jobs[j].Started {
			return jobs[i].Started < jobs[j].Started
		}
		return jobs[i].ID < jobs[j].ID
	})
	if len(jobs) > jobsMaxPerGroup {
		// Sorted oldest-first just above, so the tail is the newest.
		jobs = jobs[len(jobs)-jobsMaxPerGroup:]
	}
	return jobs
}

// jobsSnapshot returns the cached mirror for g (possibly empty/stale) without
// touching the guest — the cheap read listGroups uses on every state tick.
func jobsSnapshot(g string) []JobInfo {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	return jobsCache[g].jobs
}

// refreshJobs re-reads g's jobs from the guest and stores the mirror.
// Returns the fresh list. Errors keep the previous cache (a group mid-restart
// shouldn't blank the tree) and are logged at debug — a stopped group simply
// has no reachable agent.
func refreshJobs(g string) []JobInfo {
	if !fcRunning(g) {
		jobsMu.Lock()
		delete(jobsCache, g)
		jobsMu.Unlock()
		return nil
	}
	// Share the in-flight guard with the background refresher (audit M80).
	// The Jobs RPC called straight through, so concurrent callers each issued
	// their own guest exec for the same group — N shells in the guest, N host
	// connections, N daemon goroutines, all producing the same answer. A
	// refresh already running will publish that answer momentarily; serving
	// the current snapshot is both cheaper and no staler than waiting for a
	// duplicate of it.
	jobsMu.Lock()
	if jobsRefreshing[g] {
		jobsMu.Unlock()
		return jobsSnapshot(g)
	}
	jobsRefreshing[g] = true
	jobsMu.Unlock()
	defer func() {
		jobsMu.Lock()
		delete(jobsRefreshing, g)
		jobsMu.Unlock()
	}()
	return refreshJobsNow(g)
}

// refreshJobsNow is the guest exec itself. Callers must already hold the
// per-group in-flight marker — refreshJobs takes it, and kickJobsRefresh sets
// it before spawning its goroutine.
func refreshJobsNow(g string) []JobInfo {
	jobs, err := fcReadJobs(g)
	jobsMu.Lock()
	e := jobsCache[g]
	if err != nil {
		e.fails++
		e.failedAt = time.Now()
		fails, have := e.fails, len(e.jobs)
		jobsCache[g] = e
		jobsMu.Unlock()
		if fails == jobsFailWarnAfter {
			emitLogfG("jobs", g, "warn", "[%s] job list unreadable (%d attempts in a row, last: %v); clients show the last good list (%d jobs) until a read succeeds", g, fails, err, have)
		} else {
			emitLogfG("jobs", g, "debug", "[%s] refresh: %v", g, err)
		}
		return jobsSnapshot(g)
	}
	if e.fails >= jobsFailWarnAfter {
		defer emitLogfG("jobs", g, "info", "[%s] job list readable again after %d failed attempts (%d jobs)", g, e.fails, len(jobs))
	}
	jobsCache[g] = jobsCacheEntry{jobs: jobs, at: time.Now()}
	jobsMu.Unlock()
	return jobs
}

// dropJobsCache forgets g's job mirror. Called from destroy, before the name
// can be reused (audit M98): the cache key is the group NAME and carries no
// incarnation, so a replacement group of the same name inherited the destroyed
// one's job list — command text included — through listGroups, which attaches
// jobsSnapshot to every configured group without a synchronous refresh, and
// through refreshJobs, which deliberately serves the retained cache when the
// guest read fails.
func dropJobsCache(g string) {
	jobsMu.Lock()
	delete(jobsCache, g)
	delete(jobsRefreshing, g)
	jobsMu.Unlock()
}

// kickJobsRefresh starts one background refresh for g unless the mirror is
// fresh enough or a refresh is already in flight. force skips the TTL check
// (job_done trigger). Called from stateWatchLoop's tick and the ctl plane.
func kickJobsRefresh(g string, force bool) {
	jobsMu.Lock()
	e := jobsCache[g]
	if jobsRefreshing[g] || (!force && (time.Since(e.at) < jobsRefreshTTL || time.Since(e.failedAt) < jobsFailBackoff)) {
		jobsMu.Unlock()
		return
	}
	jobsRefreshing[g] = true
	jobsMu.Unlock()
	go func() {
		defer func() {
			jobsMu.Lock()
			delete(jobsRefreshing, g)
			jobsMu.Unlock()
		}()
		refreshJobsNow(g)
	}()
}

// decodeB64Lines decodes base64 that may arrive wrapped across lines (the
// guest's busybox base64 wraps at 76 cols).
func decodeB64Lines(s string) (string, error) {
	clean := strings.Map(func(r rune) rune {
		switch r {
		case '\n', '\r', ' ', '\t':
			return -1
		}
		return r
	}, s)
	b, err := base64.StdEncoding.DecodeString(clean)
	return string(b), err
}

// jobLogsResult is fcJobLogs' parsed guest answer.
type jobLogsResult struct {
	Job       JobInfo
	Output    string
	Truncated bool
}

const (
	jobLogsDefaultTail = int64(4096)
	jobLogsMaxTail     = int64(65536)
)

// fcJobLogs reads one job's metadata plus a base64 output tail from the
// guest. The tail is base64'd guest-side so arbitrary job output survives
// the exec op's line-oriented plumbing untouched.
func fcJobLogs(g, id string, tail int64) (*jobLogsResult, error) {
	if !jobIDRE.MatchString(id) {
		return nil, fmt.Errorf("invalid job id")
	}
	if tail <= 0 {
		tail = jobLogsDefaultTail
	}
	if tail > jobLogsMaxTail {
		tail = jobLogsMaxTail
	}
	script := `D=/workspace/.cs/jobs/` + id + `
[ -d "$D" ] || { echo NOJOB; exit 0; }
fld() { head -c 64 "$1" 2>/dev/null | tr -d '\t\n'; }
st=$(fld "$D/status"); [ -n "$st" ] || st=unknown
start=$(fld "$D/started"); [ -n "$start" ] || start=0
printf '%s\t%s\t%s\t%s\t%s\t%s\n' \
  "$st" \
  "$(fld "$D/rc")" \
  "$(fld "$D/session")" \
  "$start" \
  "$(stat -c %s "$D/out" 2>/dev/null || echo 0)" \
  "$(head -c 200 "$D/cmd" 2>/dev/null | tr '\t\n' '  ')"
tail -c ` + strconv.FormatInt(tail, 10) + ` "$D/out" 2>/dev/null | base64
true`
	out, _, err := fcExec(g, script, 15*time.Second)
	if err != nil {
		return nil, err
	}
	head, rest, _ := strings.Cut(out, "\n")
	if strings.TrimSpace(head) == "NOJOB" {
		return nil, fmt.Errorf("no such job %q in group %q", id, g)
	}
	f := strings.SplitN(head, "\t", 6)
	if len(f) < 6 {
		return nil, fmt.Errorf("unparseable job metadata")
	}
	sess, err := normalizeSession(f[2])
	if err != nil {
		sess = ""
	}
	started, _ := strconv.ParseInt(strings.TrimSpace(f[3]), 10, 64)
	size, _ := strconv.ParseInt(strings.TrimSpace(f[4]), 10, 64)
	body, err := decodeB64Lines(rest)
	if err != nil {
		return nil, fmt.Errorf("output decode: %v", err)
	}
	return &jobLogsResult{
		Job: JobInfo{
			ID: id, Status: sanitize(f[0]), RC: sanitize(f[1]), Session: sess,
			Started: started, OutSize: size, Cmd: sanitize(strings.TrimSpace(f[5])),
		},
		Output:    body,
		Truncated: size > int64(len(body)),
	}, nil
}
