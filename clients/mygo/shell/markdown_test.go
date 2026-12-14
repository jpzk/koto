package shell

import (
	"reflect"
	"testing"
)

func TestParseInline(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []Inline
	}{
		{"plain text", []Inline{{Text: "plain text"}}},
		{"run `go test` now", []Inline{{Text: "run "}, {Text: "go test", Code: true}, {Text: " now"}}},
		{"a **bold** b", []Inline{{Text: "a "}, {Text: "bold", Bold: true}, {Text: " b"}}},
		{"**`x`** y", []Inline{{Text: "x", Bold: true, Code: true}, {Text: " y"}}},
		{"`a**b**`", []Inline{{Text: "a**b**", Code: true}}},
		{"unmatched ` tick", []Inline{{Text: "unmatched ` tick"}}},
		{"2 ** 3", []Inline{{Text: "2 ** 3"}}},
		{"``a ` b``", []Inline{{Text: "a ` b", Code: true}}},
		{"`` `x` ``", []Inline{{Text: "`x`", Code: true}}},
		{"", nil},
	} {
		if got := ParseInline(tc.in); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseInline(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseMarkdown(t *testing.T) {
	in := "Here:\n```go\nfmt.Println(\"**hi**\")\n\n```\nthen **done**.\n\n"
	want := []Block{
		{Inline: []Inline{{Text: "Here:"}}},
		{Code: true, Lang: "go", Text: "fmt.Println(\"**hi**\")\n"},
		{Inline: []Inline{{Text: "then "}, {Text: "done", Bold: true}, {Text: "."}}},
	}
	if got := ParseMarkdown(in); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseMarkdownStreaming(t *testing.T) {
	// A reply cut mid code block renders what came as code.
	got := ParseMarkdown("x\n~~~\nline 1\nline")
	want := []Block{{Inline: []Inline{{Text: "x"}}}, {Code: true, Text: "line 1\nline"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v want %+v", got, want)
	}
	// A shorter or different fence does not close.
	got = ParseMarkdown("````\n```\n~~~\n````")
	if len(got) != 1 || got[0].Text != "```\n~~~" {
		t.Errorf("nested fences: %+v", got)
	}
	// Indented four spaces is not a fence.
	if got := ParseMarkdown("    ```\nx"); len(got) != 1 || got[0].Code {
		t.Errorf("indented fence: %+v", got)
	}
}
