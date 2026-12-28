package ws

import "koto/clients/mygo/backend"

var _ backend.StatsBackend = (*Client)(nil)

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
