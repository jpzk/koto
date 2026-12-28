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
