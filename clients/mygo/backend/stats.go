package backend

// SessionRef names a session; Session "" is the group's default one.
type SessionRef struct {
	Group   string `json:"group"`
	Session string `json:"session"`
}

// SessionStats are one session's Stats in an EvFleet.
type SessionStats struct {
	SessionRef
	Stats Stats `json:"stats"`
}

// MaxWatched is how many sessions one WatchStats can ask for; the bridge
// drops the rest.
const MaxWatched = 32

// StatsBackend is a Backend that can send the Stats of many sessions at once.
type StatsBackend interface {
	// WatchStats has an EvFleet with the stats of refs come every few seconds
	// on the current subscription, until the next WatchStats; none ends it.
	// It does not block. A bridge from before it ignores it.
	WatchStats(refs []SessionRef)
}

// ChatStatsBackend is a Backend that sends the subscribed session's Stats
// only while it is asked to.
type ChatStatsBackend interface {
	// ShowStats says whether the open session's numbers are on the screen.
	// Until the first call they come, as they do from a bridge from before it.
	// It does not block.
	ShowStats(on bool)
}
