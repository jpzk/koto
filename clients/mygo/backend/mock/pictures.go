package mock

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"

	"koto/clients/mygo/backend"
)

// seedPictures adds the sessions of the image checks to main
// (?mock=1&images=1): a landscape picture with a small icon, a portrait
// one, a file that is gone, two pictures in one message, and pictures the
// user sent before this client was there, one of them gone. The files are
// drawn here and join Options.Files.
func (m *Mock) seedPictures() {
	files := map[string]backend.File{
		"main/out/equity.png":  pngFile(chartPicture(1200, 640, color.RGBA{70, 130, 230, 255})),
		"main/out/drawdn.png":  pngFile(chartPicture(1000, 420, color.RGBA{220, 90, 80, 255})),
		"main/out/phone.png":   pngFile(phonePicture(780, 1688)),
		"main/assets/icon.png": pngFile(iconPicture(48)),
		"main/" + sentFile:      pngFile(chartPicture(800, 600, color.RGBA{60, 160, 110, 255})),
	}
	for k, f := range m.opt.Files {
		files[k] = f
	}
	m.opt.Files = files
	g := &m.groups[0]
	add := func(name, ask, answer string) {
		m.add(g, backend.Session{Name: name}, 12, 24000, 900, user(ask), assistant(answer))
	}
	add("landscape", "plot the equity curve and show me the new icon",
		"The curve after fees:\n\n![equity curve, 2024 to 2026](out/equity.png)\n\nThe icon is 48 x 48, shown at its own size:\n\n- assets/icon.png\n\nBoth files are in the workspace.")
	add("portrait", "how does it look on the phone?",
		"The chat at 390 x 844:\n\n![phone screenshot](out/phone.png)\n\nNothing overflows.")
	add("gone", "show me last week's chart",
		"Here it is:\n\n![last week](out/last-week.png)\n\nThe job that writes it runs every Monday.")
	add("two", "compare the two runs",
		"Run A:\n\n![run A, equity](out/equity.png)\n\nRun B, same axis:\n\n![run B, drawdown](out/drawdn.png)\n\nRun A is the better one.")
	reply := "The bars go up until the last third, then they stay flat."
	m.add(g, backend.Session{Name: "sent"}, 12, 24000, 900, sent("what do you see in this chart?", sentFile), assistant(reply),
		sent("and in the one from last month?", ".cs/uploads/img-1797000000000000000-00000000000000aa.png"), assistant("The same shape, one step lower."))
}

// sentFile is a picture of a prompt, named as the daemon names them.
const sentFile = ".cs/uploads/img-1797960000000000000-0123456789abcdef.png"

// sent is a prompt with a picture, as the bridge reads it from the log.
func sent(text, file string) line {
	return line{role: backend.RoleUser, text: text + "\n[image: " + file + "]", mime: "image/png"}
}

func pngFile(img image.Image) backend.File {
	var b bytes.Buffer
	_ = png.Encode(&b, img) // a bytes.Buffer does not fail
	return backend.File{Data: b.Bytes(), Mime: "image/png"}
}

func fill(img draw.Image, r image.Rectangle, c color.Color) {
	draw.Draw(img, r, image.NewUniform(c), image.Point{}, draw.Src)
}

// chartPicture is a chart of bars that rise and fall, on a light ground.
func chartPicture(w, h int, bar color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill(img, img.Bounds(), color.RGBA{246, 247, 249, 255})
	for y := h / 6; y < h; y += h / 6 {
		fill(img, image.Rect(0, y, w, y+2), color.RGBA{214, 218, 224, 255})
	}
	const n = 24
	for i := range n {
		top := h*3/4 - i*h/60 - (i*7%11)*h/40
		fill(img, image.Rect(w*(2*i+1)/(2*n+1), top, w*(2*i+2)/(2*n+1), h-h/12), bar)
	}
	return img
}

// phonePicture is a tall screen with a header and message rows.
func phonePicture(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fill(img, img.Bounds(), color.RGBA{28, 30, 36, 255})
	fill(img, image.Rect(0, 0, w, h/14), color.RGBA{60, 66, 80, 255})
	for i := range 9 {
		x, y := w/20, h/10+i*h/11
		if i%3 == 0 {
			x = w / 3
		}
		fill(img, image.Rect(x, y, x+w*6/10, y+h/14), color.RGBA{uint8(70 + 12*i), 110, uint8(190 - 9*i), 255})
	}
	return img
}

// iconPicture is a square in a square.
func iconPicture(n int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, n, n))
	fill(img, img.Bounds(), color.RGBA{240, 150, 40, 255})
	fill(img, image.Rect(n/4, n/4, n*3/4, n*3/4), color.RGBA{255, 255, 255, 255})
	return img
}
