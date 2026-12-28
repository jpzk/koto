package main

import (
	"strings"
	"testing"

	"koto-protocol/pb"
)

// chatOf plays frames as the client does: a msg or tool with a known id
// replaces the entry, a delta appends to it.
func chatOf(frames []any) (ids []string, text map[string]string) {
	text = map[string]string{}
	set := func(id, s string) {
		if _, ok := text[id]; !ok {
			ids = append(ids, id)
		}
		text[id] = s
	}
	for _, f := range frames {
		switch m := f.(type) {
		case msgFrame:
			set(m.ID, m.Text)
		case toolFrame:
			set(m.ID, "tool "+m.Name)
		case deltaFrame:
			set(m.ID, text[m.ID]+m.Text)
		}
	}
	return ids, text
}

func shownChat(frames []any) string {
	ids, text := chatOf(frames)
	var out []string
	for _, id := range ids {
		out = append(out, text[id])
	}
	return strings.Join(out, "|")
}

// The daemon reports a reply line by line. All of it must be in the chat,
// as one message, live and in the history, however the lines were cut into
// stream snapshots; a tool call starts a new message.
func TestReplyKeepsAllLines(t *testing.T) {
	e := func(kind, text string) *pb.Event { return &pb.Event{Event: kind, Text: text, Ts: 5} }
	prompt := &pb.Event{Event: "prompt", Msg: "show me", Ts: 1}
	tool := &pb.Event{Event: "tool", Name: "Bash", Ts: 5}
	next := &pb.Event{Event: "prompt", Msg: "more", Ts: 9}
	want := "show me|the chart:\n![c](a.png)\n```\nx\n```|tool Bash|done\nbye|more|ok"
	for name, evs := range map[string][]*pb.Event{
		"no snapshots": {prompt, e("done", "the chart:"), e("done", "![c](a.png)"), e("done", "```"), e("done", "x"), e("done", "```"),
			tool, e("done", "done"), e("done", "bye"), e("turn_end", ""), next, e("done", "ok"), e("turn_end", "")},
		"snapshots": {prompt, e("stream", "the"), e("done", "the chart:"), e("stream", "![c]"), e("stream", "![c](a.png"), e("done", "![c](a.png)"),
			e("done", "```"), e("stream", "x"), e("done", "x"), e("stream", "```"), e("done", "```"),
			tool, e("stream", "done"), e("done", "done"), e("stream", "b"), e("done", "bye"), e("turn_end", ""), next, e("stream", "ok"), e("done", "ok"), e("turn_end", "")},
		"a line's end is missed": {prompt, e("stream", "the chart:"), e("stream", "![c](a"), e("done", "![c](a.png)"), e("done", "```"), e("done", "x"), e("done", "```"),
			tool, e("done", "done"), e("done", "bye"), e("turn_end", ""), next, e("done", "ok"), e("turn_end", "")},
	} {
		t.Run(name, func(t *testing.T) {
			live := &translator{group: "tg", live: true}
			var got, deltas []any
			for _, ev := range evs {
				for _, f := range live.apply(ev) {
					got = append(got, f)
					if m, ok := f.(msgFrame); !ok || m.Role != "assistant" {
						deltas = append(deltas, f)
					}
				}
			}
			if s := shownChat(got); s != want {
				t.Errorf("live\n got %q\nwant %q", s, want)
			}
			// The text is whole before the closing msg, too.
			if s := shownChat(deltas); s != want {
				t.Errorf("deltas alone\n got %q\nwant %q", s, want)
			}
			// The daemon's history has the finished lines and no turn ends.
			hist := &translator{group: "tg"}
			var old []any
			for _, ev := range evs {
				if ev.Event != "turn_end" && ev.Event != "stream" {
					old = append(old, hist.apply(ev)...)
				}
			}
			old = append(old, hist.flushSegment()...)
			if name == "a line's end is missed" {
				return // its history has the end the live stream lacks
			}
			if s := shownChat(old); s != want {
				t.Errorf("history\n got %q\nwant %q", s, want)
			}
			// Same ids: a history sent again updates, it does not repeat.
			if s := shownChat(append(got, old...)); s != want {
				t.Errorf("live then history\n got %q\nwant %q", s, want)
			}
		})
	}
}

// Blank lines between paragraphs stay; a line that differs from what was
// streamed is corrected.
func TestReplyBlankAndCorrected(t *testing.T) {
	tr := &translator{group: "tg", live: true}
	var got []any
	for _, ev := range []*pb.Event{{Event: "prompt", Msg: "q", Ts: 1}, {Event: "done", Text: ""}, {Event: "stream", Text: "a"}, {Event: "done", Text: "a"}, {Event: "done", Text: ""},
		{Event: "stream", Text: "wrong"}, {Event: "done", Text: "b"}, {Event: "done", Text: ""}, {Event: "turn_end"}} {
		got = append(got, tr.apply(ev)...)
	}
	if s := shownChat(got); s != "q|a\n\nb" {
		t.Fatalf("got %q", s)
	}
}

// Every line the user wrote stays in the user's message, live and in the
// history: a second paragraph, a shared location, an image under it.
func TestPromptKeepsAllLines(t *testing.T) {
	const place, image = "[location: 52.52001, 13.40495 ±12 m, 2026-12-28T13:21Z]", "[image: .cs/uploads/img-1-0a1b.png]"
	own := func(kind, text string) *pb.Event { return &pb.Event{Event: kind, Text: text, Ts: 1} }
	evs := []*pb.Event{{Event: "prompt", Msg: "where am I", Ts: 1}, own("done", "roughly"), own("stream", "[loca"), own("done", place), own("done", image),
		{Event: "done", Text: "Berlin", Ts: 2}, {Event: "turn_end", Ts: 2}}
	want := "where am I\nroughly\n" + place + "\n" + image + "|Berlin"
	for _, live := range []bool{true, false} {
		tr := &translator{group: "tg", live: live}
		var got []any
		for _, ev := range evs {
			got = append(got, tr.apply(ev)...)
		}
		if s := shownChat(got); s != want {
			t.Errorf("live %v\n got %q\nwant %q", live, s, want)
		}
		if m, ok := got[len(got)-1].(msgFrame); !live && (!ok || m.Text != "Berlin") {
			t.Errorf("last frame %+v", got[len(got)-1])
		}
	}
}
