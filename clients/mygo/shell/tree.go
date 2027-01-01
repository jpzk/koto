package shell

// tree.go: what the session list shows, as a tree: group > session > goal >
// job. A job or goal sits under what started it. Here are the structure,
// the folds, each row's status and the order; rows.go draws it, and
// docs/DESIGN.md has the rules.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"koto/clients/mygo/backend"
)

type nodeKind int

const (
	kindGroup nodeKind = iota
	kindSession
	kindGoal
	kindJudge // the session a goal's judge reviews in
)

// treeNode is a row that can hold others. Jobs are leaves and stay plain
// backend.Jobs on the node that started them, with the status as shown.
type treeNode struct {
	kind  nodeKind
	key   string // names the row in folds and orders
	group string
	ref   Ref          // the session a tap opens; not for a group
	sess  *sessionNode // that session, nil when the list does not have it
	goal  *backend.Goal
	jobs  []backend.Job // the running ones
	done  []backend.Job // the rest: counted in the list, listed in the panel
	kids  []*treeNode
}

func (n *treeNode) hasChildren() bool { return len(n.kids)+len(n.jobs)+len(n.done) > 0 }

const goalPrefix, judgeSuffix = "goal-", "-judge" // daemon/sessions.go

func goalOver(status string) bool {
	return status == "met" || status == "cancelled" || status == "exhausted"
}

// buildTree nests group g's sessions, goals and jobs.
//
//   - A goal is under the session that set it, or under the goal whose
//     session that was.
//   - A goal's own session is not a row beside it: the goal's row opens it
//     and holds its jobs. The judge's session is a row under the goal, its
//     jobs are the goal's.
//   - A job is under its session.
//
// Where the parent is not in the list (the bridge marks such a session
// Gone) the group takes the row: nothing is dropped, no origin is guessed.
func (a *App) buildTree(g *groupNode) *treeNode {
	name := g.g.Name
	root := &treeNode{kind: kindGroup, key: "g/" + name, group: name}

	type set struct { // a goal and the session it was set from
		n    *treeNode
		from string
	}
	var goals []set
	work := map[string]*treeNode{} // a goal's session name -> the goal
	seen := map[string]int{}
	for _, s := range g.sessions {
		for i := range s.s.Goals {
			gl := &s.s.Goals[i]
			own := goalPrefix + gl.Name
			n := &treeNode{kind: kindGoal, key: "o/" + name + "/" + gl.Name, group: name, goal: gl, ref: Ref{name, own}}
			if seen[gl.Name]++; seen[gl.Name] > 1 {
				n.key += fmt.Sprintf("#%d", seen[gl.Name])
			}
			goals = append(goals, set{n, s.ref.Session})
			// The daemon keeps names apart; if two still share one, the
			// session is the live one's, else the later one's.
			if old := work[own]; old == nil || goalOver(old.goal.Status) || !goalOver(gl.Status) {
				work[own] = n
			}
		}
	}
	// goalOf is the goal a session belongs to, as its worker or its judge.
	goalOf := func(session string) (n *treeNode, judge bool) {
		if n := work[session]; n != nil {
			return n, false
		}
		if s, ok := strings.CutSuffix(session, judgeSuffix); ok {
			return work[s], work[s] != nil
		}
		return nil, false
	}

	holder := map[string]*treeNode{} // session name -> the row that holds what it started
	for _, s := range g.sessions {
		n, judge := goalOf(s.ref.Session)
		switch {
		case n != nil && !judge:
			n.sess = s
		case n != nil:
			if !s.s.Gone {
				n.kids = append(n.kids, &treeNode{kind: kindJudge, key: "j/" + s.ref.String(), group: name, ref: s.ref, sess: s})
			}
		case s.s.Gone:
			n = root
		default:
			n = &treeNode{kind: kindSession, key: "s/" + s.ref.String(), group: name, ref: s.ref, sess: s}
			root.kids = append(root.kids, n)
		}
		holder[s.ref.Session] = n
		for _, j := range shownJobs(s.s) {
			if j.Status = a.shownStatus(name, j.Status); j.Status == "running" {
				n.jobs = append(n.jobs, j)
			} else {
				n.done = append(n.done, j)
			}
		}
	}

	parent := map[*treeNode]*treeNode{}
	for _, s := range goals {
		p := holder[s.from]
		for up := p; up != nil; up = parent[up] {
			if up == s.n { // it would be its own ancestor
				p = root
				break
			}
		}
		parent[s.n] = p
		p.kids = append(p.kids, s.n)
	}
	return root
}

// tree is every group's tree in the order the list shows them.
func (a *App) tree() []*treeNode {
	out := make([]*treeNode, 0, len(a.groups))
	for _, g := range a.groups {
		n := a.buildTree(g)
		// Sessions are ordered; what the group holds besides them (goals
		// whose session is gone) comes after.
		i := 0
		var rest []*treeNode
		for _, k := range n.kids {
			if k.kind == kindSession {
				n.kids[i] = k
				i++
			} else {
				rest = append(rest, k)
			}
		}
		n.kids = append(a.ordered(n.key, n.kids[:i:i]), rest...)
		out = append(out, n)
	}
	return a.ordered("", out)
}

// ---- order ----

// ordered sorts rows: those with a decision or activity in them first, then
// by the latest message; main and its default session lead among equals.
//
// While the list is held (treeHeld: the operator points at it or touches
// it) the rows keep the order they had, so none moves away from under a
// click; new ones come last. The order catches up once it is let go.
func (a *App) ordered(parent string, ns []*treeNode) []*treeNode {
	type rank struct {
		active bool
		last   float64
		main   bool
	}
	rs := make(map[*treeNode]rank, len(ns))
	for _, n := range ns {
		r := rank{active: a.active(n)}
		if n.kind == kindGroup {
			r.main = n.group == "main"
			if g := a.groupNode(n.group); g != nil {
				for _, s := range g.sessions {
					r.last = max(r.last, a.sessionLast(s))
				}
			}
		} else {
			r.main, r.last = sessionName(n.ref.Session) == "default", max(a.sessionLast(n.sess), a.born[n.ref])
		}
		rs[n] = r
	}
	sort.SliceStable(ns, func(i, j int) bool {
		x, y := rs[ns[i]], rs[ns[j]]
		switch {
		case x.active != y.active:
			return x.active
		case x.last != y.last:
			return x.last > y.last
		}
		return x.main && !y.main
	})
	if a.treeHeld {
		was := map[string]int{}
		for i, k := range a.treeOrder[parent] {
			was[k] = i + 1
		}
		at := func(n *treeNode) int {
			if i := was[n.key]; i > 0 {
				return i
			}
			return len(was) + 1
		}
		sort.SliceStable(ns, func(i, j int) bool { return at(ns[i]) < at(ns[j]) })
	}
	keys := make([]string, len(ns))
	for i, n := range ns {
		keys[i] = n.key
	}
	if a.treeOrder == nil {
		a.treeOrder = map[string][]string{}
	}
	a.treeOrder[parent] = keys
	return ns
}

// ---- status ----

// nodeStatus is the one status of a row: its kind (rowStatus has them, plus
// "state", a goal's own word), its text, and how many a decision or unread
// status counts.
type nodeStatus struct {
	kind, txt string
	n         int
}

// urgency orders statuses for a folded row: decision > error > running >
// unread > the rest.
func urgency(kind string) int {
	switch kind {
	case "decision":
		return 4
	case "vm", "retry":
		return 3
	case "running", "goal":
		return 2
	case "unread":
		return 1
	}
	return 0
}

// ownStatus is a row's status without what is under it. A stopped VM is the
// group's status, not repeated on its rows.
func (a *App) ownStatus(n *treeNode) nodeStatus {
	switch n.kind {
	case kindGroup:
		if !a.vmUp(n.group) {
			return nodeStatus{kind: "vm", txt: "VM stopped"}
		}
		return nodeStatus{}
	case kindGoal:
		return a.goalStatus(n)
	}
	cd := a.cardOf(n.sess)
	cd.st.VM = true
	kind, txt := a.rowStatus(cd)
	switch kind {
	case "decision":
		return nodeStatus{kind, txt, n.sess.s.Pending}
	case "unread":
		return nodeStatus{kind, txt, n.sess.s.Unread}
	}
	return nodeStatus{kind: kind, txt: txt}
}

// goalStatus is a goal's status, by the rows' priority, with its session's
// open decisions and unread messages; a plan to approve is a decision too.
func (a *App) goalStatus(n *treeNode) nodeStatus {
	pending, unread := 0, 0
	if n.sess != nil {
		pending, unread = n.sess.s.Pending, n.sess.s.Unread
	}
	gl := n.goal
	if gl.Status == "awaiting_approval" {
		pending++
	}
	status := a.shownStatus(n.group, gl.Status)
	switch {
	case pending > 0:
		return decisionStatus(pending)
	case a.vmUp(n.group) && a.sessionWorking(n.ref) && a.activity[n.group].phase == "retry":
		return nodeStatus{kind: "retry", txt: "retrying"}
	case a.goalWorking(n.group, *gl):
		if gl.Max > 0 {
			return nodeStatus{kind: "running", txt: fmt.Sprintf("%d/%d", gl.Iteration, gl.Max)}
		}
		return nodeStatus{kind: "running", txt: "running"}
	case unread > 0:
		return nodeStatus{"unread", fmt.Sprint(unread), unread}
	case status != gl.Status:
		return nodeStatus{kind: "state", txt: "stopped"} // the group's row says why
	}
	return nodeStatus{kind: "state", txt: strings.ReplaceAll(status, "_", " ")}
}

func decisionStatus(n int) nodeStatus {
	return nodeStatus{"decision", fmt.Sprintf("Decision %d", n), n}
}

// status is what row n shows: its own status, and folded the most urgent
// one of what it hides, if that is more urgent. Decisions and unread
// messages add up.
func (a *App) status(n *treeNode) nodeStatus {
	own := a.ownStatus(n)
	if !a.folded(n.key) {
		return own
	}
	return a.rollUp(n, own)
}

func (a *App) rollUp(n *treeNode, own nodeStatus) nodeStatus {
	best, sum := own, map[string]int{own.kind: own.n}
	a.under(n, func(s nodeStatus) {
		sum[s.kind] += s.n
		if urgency(s.kind) > urgency(best.kind) {
			best = s
			if s.kind == "running" || s.kind == "goal" {
				best = nodeStatus{kind: "running", txt: "running"} // a clock or 4/10 says nothing up here
			}
		}
	})
	switch best.n = sum[best.kind]; best.kind {
	case "decision":
		best.txt = fmt.Sprintf("Decision %d", best.n)
	case "unread":
		best.txt = fmt.Sprint(best.n)
	}
	return best
}

// under calls fn with the own status of everything below n.
func (a *App) under(n *treeNode, fn func(nodeStatus)) {
	for range n.jobs {
		fn(nodeStatus{kind: "running", txt: "running"})
	}
	for _, k := range n.kids {
		fn(a.ownStatus(k))
		a.under(k, fn)
	}
}

// active: a decision waits or something runs in n or below it.
func (a *App) active(n *treeNode) bool {
	is := func(s nodeStatus) bool { return urgency(s.kind) > 1 && s.kind != "vm" }
	on := is(a.ownStatus(n))
	a.under(n, func(s nodeStatus) { on = on || is(s) })
	return on
}

// tally counts finished jobs by status: "3 done · 1 orphaned", "" for none.
func tally(jobs []backend.Job) string {
	count := map[string]int{}
	var kinds []string
	for _, j := range jobs {
		s := j.Status
		if s == "VM stopped" { // the group's row says so
			s = "stopped"
		}
		if count[s]++; count[s] == 1 {
			kinds = append(kinds, s)
		}
	}
	sort.Slice(kinds, func(i, j int) bool {
		if (kinds[i] == "done") != (kinds[j] == "done") {
			return kinds[i] == "done"
		}
		return kinds[i] < kinds[j]
	})
	for i, s := range kinds {
		kinds[i] = fmt.Sprintf("%d %s", count[s], s)
	}
	return strings.Join(kinds, " · ")
}

// ---- jobs ----

// showJobs is the one switch for background jobs in the UI. Off, no row,
// count, tooltip or status shows one, but for the number of running ones in a
// group's detail in the Stats view. The bridge still sends them, and what
// protects work (the warning before a VM restart, the check before a delete)
// still counts them. A variable only so that the tests of the job rows can
// turn it on.
var showJobs = false

// shownJobs are the jobs of s that the UI shows.
func shownJobs(s backend.Session) []backend.Job {
	if !showJobs {
		return nil
	}
	return s.Jobs
}

// ---- folds ----

// OpenedKey is where the opened rows are kept in a Store: a JSON list of row
// keys. A row not in it is folded, the default. (Older clients kept the folded
// ones in koto.folds, which is not read any more.)
const OpenedKey = "koto.opened"

const (
	maxOpened = 256 // rows kept, the latest ones
	maxRowKey = 200 // bytes of one row's key
)

// SetStore keeps the opened rows in s and takes the ones it has. What it
// cannot read opens nothing.
func (a *App) SetStore(s Store) {
	a.store, a.opened = s, nil
	a.loadGroup(s)
	v, ok := s.Get(OpenedKey)
	if !ok || len(v) > maxOpened*(maxRowKey+3) {
		return
	}
	var keys []string
	if json.Unmarshal([]byte(v), &keys) != nil {
		return
	}
	for _, k := range keys {
		if len(k) <= maxRowKey && len(k) > 2 && slices.Contains([]string{"g/", "s/", "o/"}, k[:2]) && a.folded(k) {
			a.opened = append(a.opened, k)
		}
	}
	a.opened = a.opened[max(0, len(a.opened)-maxOpened):]
}

func (a *App) folded(key string) bool { return !slices.Contains(a.opened, key) }

// toggleFold opens or folds a row. Only this changes a fold, no update from
// the bridge does; a row that is gone for a moment comes back as it was.
// The Store gets the rows that are in the tree now, so entries of gone ones
// drop out of it.
func (a *App) toggleFold(key string) {
	if i := slices.Index(a.opened, key); i >= 0 {
		a.opened = slices.Delete(a.opened, i, i+1)
	} else {
		a.opened = append(a.opened, key)
		a.opened = a.opened[max(0, len(a.opened)-maxOpened):]
	}
	if a.store == nil {
		return
	}
	here := map[string]bool{}
	var walk func(n *treeNode)
	walk = func(n *treeNode) {
		here[n.key] = true
		for _, k := range n.kids {
			walk(k)
		}
	}
	for _, g := range a.groups {
		walk(a.buildTree(g))
	}
	keep := []string{}
	for _, k := range a.opened {
		if here[k] && len(k) <= maxRowKey {
			keep = append(keep, k)
		}
	}
	b, _ := json.Marshal(keep)
	a.store.Set(OpenedKey, string(b))
}

// shownRows are the list's rows that no fold hides, top down as rowsUnder
// draws them: the whole tree, on the phone the shown group's part of it.
func (a *App) shownRows() (out []SnapRow) {
	if strings.TrimSpace(a.search) != "" {
		return nil
	}
	var walk func(n *treeNode, depth int)
	walk = func(n *treeNode, depth int) {
		st, folded := a.status(n), n.hasChildren() && a.folded(n.key)
		out = append(out, SnapRow{Key: n.key, Depth: depth, Kind: st.kind, Chip: st.txt, Folded: folded, Queued: a.nodeQueued(n)})
		if folded {
			return
		}
		jobs := func() {
			for _, j := range n.jobs {
				out = append(out, SnapRow{Key: "job/" + n.key + "/" + j.ID, Depth: depth + 1, Kind: "running", Chip: j.Status})
			}
		}
		if n.kind != kindGroup {
			jobs()
		}
		for _, k := range n.kids {
			walk(k, depth+1)
		}
		if n.kind == kindGroup {
			jobs()
		}
	}
	if a.mobile { // one group, whose own row is the header
		if g := a.listGroup(); g != nil {
			for _, k := range g.kids {
				walk(k, 0)
			}
		}
		return out
	}
	for _, g := range a.tree() {
		walk(g, 0)
	}
	return out
}
