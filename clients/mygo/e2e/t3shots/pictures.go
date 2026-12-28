package main

import "fmt"

// pictureScenes shoots the chat images (?mock=1&images=1) at 1440x900 and
// 390x844, and checks each is in its state and inside the window.
func pictureScenes(base, url string) {
	for _, v := range []struct {
		name   string
		w, h   int
		mobile bool
	}{{"desktop", 1440, 900, false}, {"mobile", 390, 844, true}} {
		p := page(base, url, v.w, v.h, v.mobile)
		for _, s := range []struct {
			session, state string
			n              int
		}{{"landscape", "shown", 2}, {"portrait", "shown", 1}, {"gone", "failed", 1}, {"two", "shown", 2}} {
			p.act(fmt.Sprintf(`select("main",%q)`, s.session))
			// Reading the state draws a frame, which gives the boxes.
			st := p.until(fmt.Sprintf("%s: %d images %s", s.session, s.n, s.state), func(st snap) bool {
				n := 0
				for _, i := range st.pictures() {
					if i.State == s.state && i.Box[2] > 0 {
						n++
					}
				}
				return n == s.n
			})
			for _, i := range st.pictures() {
				if i.Box[0] < 0 || i.Box[0]+i.Box[2] > float64(v.w) {
					fail("%s at %d: %s leaves the window: %v", s.session, v.w, i.Path, i.Box)
				}
			}
			fmt.Printf("images ok %s %s: %+v\n", v.name, s.session, st.pictures())
			p.shot("images-"+v.name+"-"+s.session+".png", v.w, v.h)
		}
		_, _ = p.call("Page.close", nil)
	}
}

type picture struct {
	Path  string     `json:"path"`
	State string     `json:"state"`
	Box   [4]float64 `json:"box"`
}

func (s snap) pictures() []picture {
	var out []picture
	if s.App != nil {
		for _, m := range s.App.Messages {
			out = append(out, m.Images...)
		}
	}
	return out
}
