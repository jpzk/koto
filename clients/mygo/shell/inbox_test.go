package shell

import (
	"testing"

	"koto/clients/mygo/backend"
)

func TestAskTextAct(t *testing.T) {
	base := backend.InboxAct{Kind: "ask", ID: "a1", Group: "g", Session: "s", Option: 2}
	got, ok := askTextAct(base, "  ship it  ")
	if !ok || !got.Allow || got.Option != 0 || got.Text != "ship it" || got.ID != "a1" || got.Session != "s" {
		t.Fatalf("typed answer: ok=%v act=%+v", ok, got)
	}
	if _, ok := askTextAct(base, "   "); ok {
		t.Fatal("blank answer must not be sent")
	}
	if _, ok := askTextAct(backend.InboxAct{Kind: "approval", ID: "x"}, "yes"); ok {
		t.Fatal("free text is only for asks")
	}
}

func TestAskDraftPerItem(t *testing.T) {
	a := &App{}
	x := backend.InboxItem{Kind: "ask", ID: "a1", Group: "g", Session: "s"}
	y := backend.InboxItem{Kind: "ask", ID: "a1", Group: "g", Session: "t"}
	*a.askDraft(x) = "one"
	if *a.askDraft(x) != "one" || *a.askDraft(y) != "" {
		t.Fatalf("drafts leak across items: x=%q y=%q", *a.askDraft(x), *a.askDraft(y))
	}
}
