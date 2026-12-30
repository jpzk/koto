package backend

import "context"

// Queued is a prompt that waits in a session's queue. Text can be the first
// part only (Cut) of Bytes. Starting: its turn has begun, and its msg, with
// QID set to this ID, comes next. By is who queued it, "" when not known.
type Queued struct {
	ID       string  `json:"id"`
	Text     string  `json:"text"`
	Cut      bool    `json:"cut,omitempty"`
	Bytes    int64   `json:"bytes,omitempty"`
	TS       float64 `json:"ts,omitempty"`
	Steer    bool    `json:"steer,omitempty"`
	Image    bool    `json:"image,omitempty"`
	Video    bool    `json:"video,omitempty"`
	By       string  `json:"by,omitempty"`
	Starting bool    `json:"starting,omitempty"`
}

// QueueBackend is a Backend whose sessions report their queue (EvQueue) and
// can send a waiting prompt now.
type QueueBackend interface {
	// SendNow has q run next, cutting the running turn. It is an error when
	// q does not wait any more; no other prompt is taken for it.
	SendNow(ctx context.Context, group, session string, q Queued) error
}
