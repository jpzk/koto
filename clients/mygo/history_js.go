//go:build js

package main

import (
	"strings"
	"syscall/js"

	"koto/clients/mygo/shell"
)

// newHistory is the tab's history for the shell, and the code of the pairing
// link the page was opened with.
func newHistory(post func(func()), onPair func(code string)) (shell.History, string) {
	h, code := shell.NewTabHistory(browserTab{}, func(fn func()) { go post(fn) }, onPair)
	// It lives as long as the page.
	js.Global().Call("addEventListener", "popstate", js.FuncOf(func(js.Value, []js.Value) any {
		h.Popped()
		return nil
	}))
	return h, code
}

// browserTab is window as a shell.Tab. An entry's state is two numbers,
// {koto: index, over: depth}.
type browserTab struct{}

func (browserTab) URL() (page, fragment string) {
	loc := js.Global().Get("location")
	return loc.Get("pathname").String() + loc.Get("search").String(), strings.TrimPrefix(loc.Get("hash").String(), "#")
}

func (browserTab) State() (index, depth int, ours bool) {
	st := js.Global().Get("history").Get("state")
	if st.Type() != js.TypeObject {
		return 0, 0, false
	}
	i, d := st.Get("koto"), st.Get("over")
	if i.Type() != js.TypeNumber || d.Type() != js.TypeNumber {
		return 0, 0, false
	}
	return i.Int(), d.Int(), true
}

// SetState reports false when the browser refuses: they limit how often a page
// may, and Safari throws then.
func (browserTab) SetState(push bool, index, depth int, ours bool, url string) (ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	fn, state := "replaceState", js.Null()
	if push {
		fn = "pushState"
	}
	if ours {
		state = js.ValueOf(map[string]any{"koto": index, "over": depth})
	}
	js.Global().Get("history").Call(fn, state, "", url)
	return true
}

func (browserTab) Go(n int) { js.Global().Get("history").Call("go", n) }
