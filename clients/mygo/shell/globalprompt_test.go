package shell

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What prompts/global.md tells the agents about images and videos is what this
// client does. The daemon's caps are checked there (TestGlobalPromptMediaCaps).
func TestGlobalPromptMedia(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "prompts", "global.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, sec, ok := strings.Cut(string(b), "\n## Showing images and videos\n")
	if !ok {
		t.Fatal("no images and videos section")
	}
	sec, _, _ = strings.Cut(sec, "\n## ")
	flat := strings.Join(strings.Fields(sec), " ")
	for _, want := range []string{
		fmt.Sprintf("Images: %s, at most %d MB and %d megapixels", strings.Join(imageExts, " "), MaxImageBytes>>20, MaxInlinePixels/1_000_000),
		fmt.Sprintf("Videos: %s, at most", strings.Join(videoExts, " ")),
		fmt.Sprintf("At most %d images and videos per message", ImagesPerMessage),
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("global.md does not say %q", want)
		}
	}

	shows := func(s string) bool {
		for _, bl := range ParseChat(s) {
			if bl.Image != nil {
				return true
			}
		}
		return false
	}
	example := ""
	for _, l := range strings.Split(sec, "\n") {
		if strings.HasPrefix(l, "![") {
			example = l
		}
	}
	if !shows(example) {
		t.Errorf("the example %q shows nothing", example)
	}
	for in, want := range map[string]bool{
		"![x](out/a.png)":             true,
		"![x](out/a.webm)":            true,
		"![x](out/a_b-1+2@3.png)":     true,
		"![x](a.png)":                 false,
		"![x](/workspace/a.png)":      false,
		"![x](out/a b.png)":           false,
		"![x](.out/a.png)":            false,
		"![x](out/.a.png)":            false,
		"![x](https://e.com/o/a.png)": false,
		"```\n![x](out/a.png)\n```":   false,
	} {
		if got := shows(in); got != want {
			t.Errorf("%q shows: %v, global.md says %v", in, got, want)
		}
	}
}
