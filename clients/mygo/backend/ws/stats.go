package ws

import "koto/clients/mygo/backend"

var (
	_ backend.StatsBackend     = (*Client)(nil)
	_ backend.ChatStatsBackend = (*Client)(nil)
)

// WatchStats implements backend.StatsBackend. A new socket is asked again.
func (c *Client) WatchStats(refs []backend.SessionRef) {
	c.mu.Lock()
	c.watch = refs
	c.mu.Unlock()
	go c.sendWatch()
}

// sendWatch tells the bridge the latest WatchStats. Calls may overtake each
// other; each sends what counts by then, so the last one sent is right.
func (c *Client) sendWatch() {
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	c.mu.Lock()
	refs := c.watch
	c.mu.Unlock()
	_ = c.write(frame{T: "stats_watch", Refs: refs}) // offline: serve sends it
}

// ShowStats implements backend.ChatStatsBackend. A new socket is told again.
func (c *Client) ShowStats(on bool) {
	c.mu.Lock()
	was := c.statsHeld
	c.statsHeld = !on
	c.mu.Unlock()
	if was == on {
		go c.sendShown()
	}
}

// sendShown tells the bridge the latest ShowStats, as sendWatch does.
func (c *Client) sendShown() {
	c.watchMu.Lock()
	defer c.watchMu.Unlock()
	c.mu.Lock()
	f := frame{T: "stats_live"}
	if c.statsHeld {
		f.T = "stats_hold"
	}
	c.mu.Unlock()
	_ = c.write(f) // offline: serve sends it
}
