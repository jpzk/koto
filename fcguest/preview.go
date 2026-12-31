package main

// preview.go: small copies of large pictures for the chat, on the ReadFile RPC
// (GuestReadFileReq.preview). They are made here because the host decodes no
// image, and the picture is the worker's own.
//
// The worker writes the picture, so what it may cost is bounded: one at a time,
// memory by the header before anything decodes, and time, checked all along.
// Whatever goes wrong, the answer is the file itself, as from an agent that
// knows no previews.

import (
	"errors"
	"image"
	"time"

	"koto-fcagent/picture"
)

type previews struct {
	slot chan struct{} // one at a time
	time time.Duration // for one, the wait for the slot included; the host gives up after 15 s
	opt  picture.Options
}

var previewer = newPreviews()

func newPreviews() *previews {
	return &previews{
		slot: make(chan struct{}, 1),
		time: 6 * time.Second,
		opt: picture.Options{
			// Twice the largest room a picture has in the chat (imageBox in
			// clients/mygo/shell/chatimage.go), so it is sharp and as large
			// there as the original.
			Box:     image.Pt(2*760, 2*320),
			Quality: 82,
			Enough:  100 << 10,
			Memory:  128 << 20,
		},
	}
}

// make is a small copy of data, or data itself.
func (p *previews) make(data []byte, mime string) ([]byte, string) {
	if mime != "image/jpeg" && mime != "image/png" || len(data) <= p.opt.Enough {
		return data, mime
	}
	end := time.Now().Add(p.time)
	select {
	case p.slot <- struct{}{}:
		defer func() { <-p.slot }()
	case <-time.After(p.time):
		return data, mime
	}
	o := p.opt
	o.Step = func() error {
		if time.Now().After(end) {
			return errors.New("out of time")
		}
		return nil
	}
	r, err := picture.Shrink(data, mime, picture.Orientation(data, mime), o)
	if err != nil {
		return data, mime
	}
	return r.Data, r.Mime
}
