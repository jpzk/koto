package backend

import "context"

// Created is what the daemon made of a CreateSession: the permission mode
// the session starts in ("" is yolo) and a remark, if there is one.
type Created struct{ Mode, Notice string }

// SessionBackend is a Backend that can create and delete one named session
// of a group. Both return once the daemon has answered. There is no way to
// ask for the default session or for a whole group.
type SessionBackend interface {
	CreateSession(ctx context.Context, group, session string) (Created, error)
	// DeleteSession forgets the session's conversation and transcript for
	// good. It is refused while the session has live work.
	DeleteSession(ctx context.Context, group, session string) error
}
