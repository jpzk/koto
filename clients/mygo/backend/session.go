package backend

import "context"

// Created is what the daemon made of a CreateSession or SetSessionMode: the
// permission mode the session has ("" is yolo) and a remark, if there is one.
type Created struct{ Mode, Notice string }

// ErrNotListed is a ClearSession whose first half worked: the conversation is
// gone, but the daemon has dropped the session and did not list it again.
type ErrNotListed struct{ Why string }

func (e ErrNotListed) Error() string { return e.Why }

// ErrBusy is a DeleteSession that only live work is in the way of.
type ErrBusy struct{ Why string }

func (e ErrBusy) Error() string { return e.Why }

// ModeBackend is a Backend that can change a session's permission mode.
type ModeBackend interface {
	// SetSessionMode gives the session, "" or "default" for the default one,
	// the mode "plan", "confirm" or "yolo" and returns the one the daemon says
	// it has, with a remark if there is one. A running turn is stopped and
	// begun again in it, and its open approvals are denied. It returns once the
	// daemon has answered, which may take 10 s and more.
	SetSessionMode(ctx context.Context, group, session, mode string) (Created, error)
}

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
