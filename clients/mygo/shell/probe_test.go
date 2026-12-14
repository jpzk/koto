package shell

import (
	"testing"

	"koto/clients/mygo/backend"
	"koto/clients/mygo/backend/mock"
)

// The snapshot the e2e driver reads mirrors the tree, the selection and
// the chat, and ClickLink acts as a click on a link in the chat does.
func TestSnapshotAndClickLink(t *testing.T) {
	h := newHarnessWith(t, mock.Options{Files: map[string]backend.File{
		"main/goal/y/shot.png": {Data: pngBytes(t, 8, 6), Mime: "image/png"},
	}})
	ch := h.app.current()
	h.app.apply(ch, backend.Event{T: backend.EvMsg, ID: "s1", Role: backend.RoleAssistant,
		Text: "see https://koto.dev/e2e and goal/y/shot.png"})
	h.tt.Frame()
	s := h.app.Snapshot()
	if s.Layout != "desktop" || s.Width != 1100 || !s.Loaded || s.Selected == "" || len(s.Groups) == 0 {
		t.Fatalf("snapshot %+v", s)
	}
	if last := s.Messages[len(s.Messages)-1]; last.Role != backend.RoleAssistant || last.Text != "see https://koto.dev/e2e and goal/y/shot.png" {
		t.Fatalf("last message %+v", last)
	}

	if h.app.ClickLink("just words") {
		t.Fatal("plain text accepted as a link")
	}
	if !h.app.ClickLink("https://koto.dev/e2e") {
		t.Fatal("https URL refused")
	}
	h.tt.Frame()
	if got := h.tt.OpenedURLs(); len(got) != 1 || got[0] != "https://koto.dev/e2e" {
		t.Fatalf("opened %q", got)
	}
	h.app.ClickLink("http://plain.io/y")
	h.tt.Frame()
	if c := h.app.Snapshot().Confirm; c != "http://plain.io/y" {
		t.Fatalf("http link not held for confirmation: %q", c)
	}
	h.app.ConfirmLink(true)
	h.tt.Frame()
	if got := h.tt.OpenedURLs(); len(got) != 2 || got[1] != "http://plain.io/y" {
		t.Fatalf("opened %q", got)
	}

	if !h.app.ClickLink("goal/y/shot.png") {
		t.Fatal("workspace path refused")
	}
	h.tt.Frame() // the click lands on the next frame, which starts the load
	h.drainUntil("viewer loaded", func() bool { return h.app.ViewerState() == "image" })
	if s := h.app.Snapshot(); s.ViewerPath != "goal/y/shot.png" || s.ViewerMime != "image/png" {
		t.Fatalf("viewer %+v", s)
	}
	h.app.CloseViewer()
	h.app.SetDraft("hi")
	if h.app.Snapshot().Draft != "hi" || h.app.Snapshot().Viewer != "" {
		t.Fatal("draft / close viewer")
	}
}

// The daemon's default session ("") is labelled "default".
func TestDefaultSessionName(t *testing.T) {
	if got := (Ref{Group: "tg"}).String(); got != "tg/default" {
		t.Fatalf("Ref.String() = %q", got)
	}
	if got := SessionLabel(backend.Session{Name: "", Unread: 2}); got != "default [2]" {
		t.Fatalf("SessionLabel = %q", got)
	}
	if got := SessionLabel(backend.Session{Name: "lab"}); got != "lab" {
		t.Fatalf("SessionLabel = %q", got)
	}
}
