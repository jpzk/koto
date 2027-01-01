package backend

import "context"

// Created is what the daemon made of a CreateSession: the permission mode
// the session starts in ("" is yolo) and a remark, if there is one.
type Created struct{ Mode, Notice string }

// ErrNotListed is a ClearSession whose first half worked: the conversation is
// gone, but the daemon has dropped the session and did not list it again.
type ErrNotListed struct{ Why string }

func (e ErrNotListed) Error() string { return e.Why }

// ErrBusy is a DeleteSession that only live work is in the way of.
type ErrBusy struct{ Why string }

func (e ErrBusy) Error() string { return e.Why }

// SessionBackend is a Backend that can create, delete and clear one session of
// a group. All return once the daemon has answered. There is no way to ask for
// a whole group, and only ClearSession takes the default session.
type SessionBackend interface {
	CreateSession(ctx context.Context, group, session string) (Created, error)
	// DeleteSession forgets the session's conversation and transcript for
	// good. With live work it is refused with ErrBusy unless force, which ends
	// the session's turn and drops its queue; its jobs and goals go on.
	DeleteSession(ctx context.Context, group, session string, force bool) error
	// ClearSession forgets the conversation and transcript for good and keeps
	// the session, empty, with its name and mode. It is refused while a turn,
	// a decision or a goal of the session is under way.
	ClearSession(ctx context.Context, group, session string) error
}
