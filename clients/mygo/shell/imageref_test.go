package shell

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// shape writes blocks as one string: text as is, code as {..}, an image as
// <alt|path>, blocks apart by "/ ".
func shape(bs []Block) string {
	var out []string
	for _, b := range bs {
		switch {
		case b.Image != nil:
			out = append(out, "<"+b.Image.Alt+"|"+b.Image.Path+">")
		case b.Code:
			out = append(out, "{"+b.Text+"}")
		default:
			s := ""
			for _, in := range b.Inline {
				if in.Code {
					s += "`" + in.Text + "`"
				} else {
					s += in.Text
				}
			}
			out = append(out, s)
		}
	}
	return strings.Join(out, " / ")
}

func TestParseChatImages(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		// ![alt](path), in place.
		{"![a chart](e2e/c.png)", "<a chart|e2e/c.png>"},
		{"![](/workspace/e2e/c.png)", "<|e2e/c.png>"},
		{"![x](./e2e/c.png)", "<x|e2e/c.png>"},
		{"before ![x](a/b.png) after", "before  / <x|a/b.png> / after"},
		{"one\n![x](a/b.png)\ntwo", "one / <x|a/b.png> / two"},
		{"![x](a/1.png) ![y](a/2.jpg)", "<x|a/1.png> / <y|a/2.jpg>"},
		{"- ![x](a/b.png)\n- text", "<x|a/b.png> / - text"},
		{"**![x](a/b.png)**", "<x|a/b.png>"},
		{"![a [b] c](a/b.png)", "<a [b] c|a/b.png>"},
		{"![x](a/b.dat)", "<x|a/b.dat>"}, // the content decides
		// A path alone on its line.
		{"a/b.png", "<|a/b.png>"},
		{"/workspace/a/b.webp", "<|a/b.webp>"},
		{"see:\n  a/b.JPEG  \nok", "see: / <|a/b.JPEG> / ok"},
		{"`a/b.png`", "<|a/b.png>"},
		{"- a/b.png\n- `a/c.gif`\n1. a/d.jpg", "<|a/b.png> / <|a/c.gif> / <|a/d.jpg>"},
		// Not alone, or not an image by name.
		{"see a/b.png", "see a/b.png"},
		{"a/b.png is new", "a/b.png is new"},
		{"a/b.png.", "a/b.png."},
		{"a/b.md", "a/b.md"},
		{"b.png", "b.png"},
		// Code stays code.
		{"```\n![x](a/b.png)\na/b.png\n```", "{![x](a/b.png)\na/b.png}"},
		{"```\na/b.png", "{a/b.png}"},
		{"`![x](a/b.png)`", "`![x](a/b.png)`"},
		{"`one\na/b.png\ntwo`", "`one\na/b.png\ntwo`"},
		{"    a/b.png", "    a/b.png"},
		{"\\![x](a/b.png)", "\\![x](a/b.png)"},
		// Refused targets stay text.
		{"![x](http://h/a.png)", "![x](http://h/a.png)"},
		{"![x](https://h/a.png)", "![x](https://h/a.png)"},
		{"![x](HTTPS://h/a.png)", "![x](HTTPS://h/a.png)"},
		{"![x](//h/a.png)", "![x](//h/a.png)"},
		{"![x](data:image/png;base64,aa/bb.png)", "![x](data:image/png;base64,aa/bb.png)"},
		{"![x](file:///workspace/a/b.png)", "![x](file:///workspace/a/b.png)"},
		{"![x](javascript:a/b.png)", "![x](javascript:a/b.png)"},
		{"![x](../a/b.png)", "![x](../a/b.png)"},
		{"![x](a/../b.png)", "![x](a/../b.png)"},
		{"![x](/workspace/../etc/b.png)", "![x](/workspace/../etc/b.png)"},
		{"![x](/etc/b.png)", "![x](/etc/b.png)"},
		{"![x](.cs/uploads/b.png)", "![x](.cs/uploads/b.png)"},
		{"![x](/workspace/.cs/b.png)", "![x](/workspace/.cs/b.png)"},
		{"![x](a/.hid/b.png)", "![x](a/.hid/b.png)"},
		{"![x](a/.b.png)", "![x](a/.b.png)"},
		{"![x](a\\b/c.png)", "![x](a\\b/c.png)"},
		{"![x](a%2f../b/c.png)", "![x](a%2f../b/c.png)"},
		{"![x](a/b.png?u=1)", "![x](a/b.png?u=1)"},
		{"http://h/a.png", "http://h/a.png"},
		{".cs/a/b.png", ".cs/a/b.png"},
		{"../a/b.png", "../a/b.png"},
		// Broken syntax.
		{"![x](a/b.png", "![x](a/b.png"},
		{"![x]\n(a/b.png)", "![x]\n(a/b.png)"},
		{"![x\\", "![x\\"},
		{"![x/", "![x/"},
		{"![/", "![/"},
	} {
		if got := shape(ParseChat(c.in)); got != c.want {
			t.Errorf("ParseChat(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

// Every prefix of a message, as it streams: an image only appears once its
// reference is whole, and one that appeared stays.
func TestParseChatStreaming(t *testing.T) {
	for _, c := range []struct{ msg, whole string }{
		{"see ![x](a/b.png) ok", "see ![x](a/b.png)"},
		{"see\na/b.png\nok", "see\na/b.png\n"},
		{"`![x](a/b.png)` ![y](a/c.png)", "`![x](a/b.png)` ![y](a/c.png)"},
		{"```\n![x](a/b.png)\n```\n![y](a/c.png)", "```\n![x](a/b.png)\n```\n![y](a/c.png)"},
	} {
		for i := range c.msg {
			has := strings.Contains(shape(ParseChat(c.msg[:i]+Cursor)), "<")
			if want := i >= len(c.whole); has != want {
				t.Errorf("%q: image %v, want %v", c.msg[:i], has, want)
			}
		}
	}
	// A longer name is not fetched as the shorter one.
	if got := shape(ParseChat("a/b.png" + Cursor)); strings.Contains(got, "<") {
		t.Errorf("open path line: %q", got)
	}
}

func TestParseChatLimit(t *testing.T) {
	var b strings.Builder
	for i := range 20 {
		fmt.Fprintf(&b, "![i%d](a/%d.png)\n", i, i)
	}
	images, links := 0, 0
	for _, bl := range ParseChat(b.String()) {
		if bl.Image != nil {
			images++
		}
		for _, in := range bl.Inline {
			for _, sp := range DetectLinks(in.Text) {
				if sp.Kind == LinkPath {
					links++
				}
			}
		}
	}
	if images != ImagesPerMessage || links != 20-ImagesPerMessage {
		t.Errorf("%d images, %d links", images, links)
	}
}

func TestAltClean(t *testing.T) {
	bs := ParseChat("![a\u202eb\x1b0m](x/y.png)")
	if len(bs) != 1 || bs[0].Image == nil || bs[0].Image.Alt != "ab0m" {
		t.Errorf("%s", shape(bs))
	}
	if r := []rune(cleanAlt(strings.Repeat("ä", 500))); len(r) != 201 {
		t.Errorf("alt of %d runes", len(r))
	}
}

// Text without images parses as before.
func TestParseChatSameWithout(t *testing.T) {
	s := "a **b** c/d.md\n\n- x\n- y\n```go\nz\n```\nend 1/2"
	if a, b := ParseChat(s), ParseMarkdown(s); !reflect.DeepEqual(a, b) {
		t.Errorf("%+v\n%+v", a, b)
	}
}

// The target of an image that does not show is a link.
func TestImageTargetLink(t *testing.T) {
	sp := DetectLinks("see ![my pic](http://h/a.png), ok")
	if len(sp) != 3 || sp[1].Kind != LinkURL || sp[1].Target != "http://h/a.png" || sp[2].Text != "), ok" {
		t.Errorf("%+v", sp)
	}
}
