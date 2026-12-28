package mock

import (
	"strings"

	"koto/clients/mygo/backend"
)

// LongLink is an address wider than any window, for the overflow checks.
var LongLink = "https://long.example/" + strings.Repeat("a-long-segment-", 24) + "end?token=" + strings.Repeat("0123456789abcdef", 12)

// seedLinks adds the sessions of the link checks to main
// (?mock=1&links=1): links of each kind, addresses wider than the window,
// links that hide where they go, and enough text to scroll over a link.
func (m *Mock) seedLinks() {
	files := map[string]backend.File{
		"main/notes/report.md": {Data: []byte("# Report\n\nThe numbers are in [the guide](https://docs.example/guide)."), Mime: "text/markdown"},
	}
	for k, f := range m.opt.Files {
		files[k] = f
	}
	m.opt.Files = files
	g := &m.groups[0]
	add := func(name string, lines ...line) { m.add(g, backend.Session{Name: name}, 12, 24000, 900, lines...) }
	add("links", user("where is all of it? I had https://mine.example/list open"),
		tool("bash", "curl -s https://tool.example/api", "GET https://tool.example/api\n200 OK"),
		assistant("## The [guide](https://docs.example/guide)\n\nhttps://bare.example/page\n\nnotes/report.md\n\n"+
			"- **[changelog](https://docs.example/changes)** and www.koto.example\n- [report](notes/report.md), the same file\n\n"+
			"```\ncurl -O https://code.example/a.tar.gz\n```"))
	add("links-hostile", user("is my account fine?"),
		assistant("Log in here:\n\n[bank.example](https://evil.example/login)\n\n[plain page](http://plain.example/)\n\n[run me](javascript:alert(1))"))
	add("links-long", user("the long one: "+LongLink),
		assistant(LongLink+"\n\n- [a link with a text of "+strings.Repeat("many ", 30)+"words]("+LongLink+")\n\n```\n"+LongLink+"\n```"))
	add("links-scroll", user("go on"),
		assistant(strings.Repeat("A line above, so that there is something to scroll.\n\n", 40)+
			"[swipe me](https://docs.example/swipe)\n\n"+strings.Repeat("A line below.\n\n", 6)))
}

// linkInbox is the inbox of the link checks.
func (m *Mock) linkInbox() []backend.InboxItem {
	return []backend.InboxItem{
		{Kind: "ask", ID: "link-ask", Group: "main", Session: "links", Title: "Merge it?", TS: m.ts(-2 * 60e9),
			Body: "[pull request](https://inbox.example/pull/7)\nThe notes are in notes/report.md", Options: []string{"yes", "no"}},
		{Kind: "note", ID: "link-note", Group: "main", Session: "links", Title: "Build done", TS: m.ts(-3 * 60e9),
			Body: "https://inbox.example/build/9\n" + LongLink},
	}
}
