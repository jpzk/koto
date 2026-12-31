package backend

import "context"

// PinBackend is a Backend whose daemon can keep pins (Group.CanPin says
// whether it does). A pin is the same for every client. Both return once the
// daemon has answered, and the list has the change by then.
type PinBackend interface {
	PinGroup(ctx context.Context, group string, on bool) error
	PinSession(ctx context.Context, group, session string, on bool) error
}
