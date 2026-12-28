//go:build !js

// Command videodriver makes and plays the test clip of clients/mygo/e2e/video.sh.
//
//	videodriver frames -cdp URL -out F         Chromium draws one picture per second
//	                                           of the clip and encodes it (WebP = one
//	                                           VP8 key frame)
//	videodriver mkclip -frames F -out clip.webm   mux them into a seekable WebM
//	                                           (runs inside the guest VM)
//	videodriver model -addr A                  the scripted model of the agent (model.go)
//	videodriver play -cdp URL -url U -code C -group G -path P
//	                                           log in to koto-web, play and seek
//
// The middle of every picture is one flat colour that encodes its second, so
// play can tell from the pixels that a seek showed the right part of the file.
// No codec or clip from elsewhere is needed.
package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

const (
	clipSeconds = 60
	clipFPS     = 10
	clipW       = 640
	clipH       = 360
)

func main() {
	log.SetFlags(0)
	if len(os.Args) < 2 {
		log.Fatal("usage: videodriver frames|mkclip|play|model [flags]")
	}
	fs := flag.NewFlagSet(os.Args[1], flag.ExitOnError)
	cdpURL := fs.String("cdp", "", "DevTools http base URL")
	frames := fs.String("frames", "", "frames file")
	out := fs.String("out", "", "output file")
	base := fs.String("url", "", "koto-web base URL")
	addr := fs.String("addr", "", "listen address of the model")
	code := fs.String("code", "", "koto-web login code")
	group := fs.String("group", "", "group")
	path := fs.String("path", "", "video path in the group's workspace")
	_ = fs.Parse(os.Args[2:])
	var err error
	switch os.Args[1] {
	case "frames":
		err = makeFrames(*cdpURL, *out)
	case "mkclip":
		err = makeClip(*frames, *out)
	case "model":
		err = serveModel(*addr)
	case "play":
		err = play(*cdpURL, *base, *code, *group, *path)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Fatalf("FAIL %s: %v", os.Args[1], err)
	}
}

// colourJS maps a second to its colour and back (nearest).
const colourJS = `
const colour = s => [30+(s%6)*38, 30+(Math.floor(s/6)%6)*38, 60+Math.floor(s/36)*120];
const second = p => { let best = -1, d = 1e9;
  for (let s = 0; s < 72; s++) { const c = colour(s), e = Math.hypot(c[0]-p[0], c[1]-p[1], c[2]-p[2]); if (e < d) { d = e; best = s; } }
  return d < 18 ? best : -1; };
`

func makeFrames(cdpURL, out string) error {
	c, err := dial(cdpURL)
	if err != nil {
		return err
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	for s := range clipSeconds {
		var b64 string
		// Noise around the flat middle gives the clip a real bit rate.
		if err := c.eval(fmt.Sprintf(`(() => { %s
			const cv = document.createElement('canvas'); cv.width = %d; cv.height = %d;
			const x = cv.getContext('2d', {alpha: false}), im = x.createImageData(cv.width, cv.height);
			let r = %d * 7919 + 1;
			for (let i = 0; i < im.data.length; i += 4) { r = (r * 48271) %% 2147483647; im.data[i] = r & 255; im.data[i+1] = r >> 8 & 255; im.data[i+2] = r >> 16 & 255; im.data[i+3] = 255; }
			x.putImageData(im, 0, 0); x.fillStyle = 'rgb(' + colour(%d) + ')'; x.fillRect(200, 100, 240, 160);
			return cv.toDataURL('image/webp', 0.8).split(',')[1]; })()`, colourJS, clipW, clipH, s, s), &b64); err != nil {
			return err
		}
		webp, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return err
		}
		vp8, err := vp8Chunk(webp)
		if err != nil {
			return err
		}
		if err := binary.Write(f, binary.BigEndian, uint32(len(vp8))); err != nil {
			return err
		}
		if _, err := f.Write(vp8); err != nil {
			return err
		}
	}
	return f.Close()
}

// vp8Chunk returns the lossy bitstream of a WebP file.
func vp8Chunk(b []byte) ([]byte, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WEBP" {
		return nil, fmt.Errorf("not a WebP file")
	}
	for b = b[12:]; len(b) >= 8; {
		n := int(binary.LittleEndian.Uint32(b[4:]))
		if n > len(b)-8 {
			break
		}
		if string(b[:4]) == "VP8 " {
			return b[8 : 8+n], nil
		}
		b = b[min(len(b), 8+n+n%2):]
	}
	return nil, fmt.Errorf("no VP8 chunk")
}

// el is one EBML element with an 8-byte size.
func el(id uint32, parts ...[]byte) []byte {
	var idb [4]byte
	binary.BigEndian.PutUint32(idb[:], id)
	i := 0
	for idb[i] == 0 {
		i++
	}
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	b := append(make([]byte, 0, 12+n), idb[i:]...)
	b = binary.BigEndian.AppendUint64(b, 1<<56|uint64(n))
	for _, p := range parts {
		b = append(b, p...)
	}
	return b
}

func num(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }

// makeClip writes one cluster per second, every frame a key frame, with the
// cue index ahead of the clusters.
func makeClip(frames, out string) error {
	raw, err := os.ReadFile(frames)
	if err != nil {
		return err
	}
	var clusters [][]byte
	for s := 0; len(raw) >= 4; s++ {
		n := int(binary.BigEndian.Uint32(raw))
		if n > len(raw)-4 {
			return fmt.Errorf("frames file is cut short")
		}
		parts := [][]byte{el(0xE7, num(uint64(s*1000)))}
		for i := range clipFPS {
			head := []byte{0x81, 0, 0, 0x80} // track 1, relative time, key frame
			binary.BigEndian.PutUint16(head[1:], uint16(i*1000/clipFPS))
			parts = append(parts, el(0xA3, head, raw[4:4+n]))
		}
		clusters = append(clusters, el(0x1F43B675, parts...))
		raw = raw[4+n:]
	}
	if len(clusters) != clipSeconds {
		return fmt.Errorf("%d pictures, want %d", len(clusters), clipSeconds)
	}
	info := el(0x1549A966, el(0x2AD7B1, num(1e6)), el(0x4489, num(math.Float64bits(clipSeconds*1000))),
		el(0x4D80, []byte("koto e2e")), el(0x5741, []byte("koto e2e")))
	tracks := el(0x1654AE6B, el(0xAE, el(0xD7, num(1)), el(0x73C5, num(1)), el(0x83, num(1)), el(0x86, []byte("V_VP8")),
		el(0xE0, el(0xB0, num(clipW)), el(0xBA, num(clipH)))))
	cues := func(first int) []byte {
		var points [][]byte
		for s, c := range clusters {
			points = append(points, el(0xBB, el(0xB3, num(uint64(s*1000))), el(0xB7, el(0xF7, num(1)), el(0xF1, num(uint64(first))))))
			first += len(c)
		}
		return el(0x1C53BB6B, points...)
	}
	index := cues(len(info) + len(tracks) + len(cues(0))) // every number is 8 bytes: the size is fixed
	body := append([][]byte{info, tracks, index}, clusters...)
	header := el(0x1A45DFA3, el(0x4286, num(1)), el(0x42F7, num(1)), el(0x42F2, num(4)), el(0x42F3, num(8)),
		el(0x4282, []byte("webm")), el(0x4287, num(2)), el(0x4285, num(2)))
	return os.WriteFile(out, append(header, el(0x18538067, body...)...), 0o644)
}

func play(cdpURL, base, code, group, path string) error {
	c, err := dial(cdpURL)
	if err != nil {
		return err
	}
	for _, m := range []string{"Page.enable", "Network.enable"} {
		if _, err := c.call(m, nil); err != nil {
			return err
		}
	}
	if _, err := c.call("Page.navigate", map[string]any{"url": base}); err != nil {
		return err
	}
	time.Sleep(time.Second)
	var status int
	if err := c.eval(fmt.Sprintf(`fetch('/auth', {method: 'POST', body: JSON.stringify({code: %q})}).then(async r => {
		if (r.ok) window.secret = (await r.json()).secret; return r.status; })`, code), &status); err != nil || status != 200 {
		return fmt.Errorf("login: %d, %v", status, err)
	}
	// One ticket is enough: it lasts longer than this takes.
	var ticket string
	if err := c.eval(fmt.Sprintf(`fetch('/video/ticket', {method: 'POST', headers: {'X-Koto-Secret': window.secret},
		body: JSON.stringify({group: %q, path: %q})}).then(async r => r.ok ? (await r.json()).ticket : '')`, group, path), &ticket); err != nil || ticket == "" {
		return fmt.Errorf("no video ticket: %v", err)
	}
	src := "/video?" + url.Values{"group": {group}, "path": {path}, "ticket": {ticket}}.Encode()
	var info struct {
		Duration, Width, Height float64
		MP4                     string
	}
	if err := c.eval(fmt.Sprintf(`new Promise((ok, no) => { %s
		const v = document.createElement('video'); window.v = v; v.muted = true; v.preload = 'metadata';
		window.shown = () => { const c = document.createElement('canvas'); c.width = v.videoWidth; c.height = v.videoHeight;
			const x = c.getContext('2d'); x.drawImage(v, 0, 0); return second(x.getImageData(c.width/2, c.height/2, 1, 1).data); };
		v.onerror = () => no(new Error('video error ' + v.error.code + ' ' + v.error.message));
		v.onloadedmetadata = () => ok({Duration: v.duration, Width: v.videoWidth, Height: v.videoHeight, MP4: v.canPlayType('video/mp4; codecs="avc1.42E01E"')});
		v.src = %q; document.body.append(v); })`, colourJS, src), &info); err != nil {
		return err
	}
	log.Printf("metadata: %+v (MP4 = this Chromium's answer for H.264, empty is no)", info)
	if info.Duration != clipSeconds || info.Width != clipW || info.Height != clipH {
		return fmt.Errorf("wrong metadata")
	}
	var at struct {
		T     float64
		Shown int
	}
	if err := c.eval(`(async () => { await v.play(); const end = Date.now() + 30000;
		while (v.currentTime < 2.3) { if (v.error || Date.now() > end) throw new Error('stuck at ' + v.currentTime); await new Promise(r => setTimeout(r, 50)); }
		v.pause(); await new Promise(r => setTimeout(r, 300)); return {T: v.currentTime, Shown: shown()}; })()`, &at); err != nil {
		return fmt.Errorf("play: %w", err)
	}
	log.Printf("played to %.2f s, the picture is second %d", at.T, at.Shown)
	if math.Abs(float64(at.Shown)-math.Floor(at.T)) > 1 {
		return fmt.Errorf("wrong picture while playing")
	}
	for _, t := range []float64{55.5, 20.5, 41.5, 3.5} {
		if err := c.eval(fmt.Sprintf(`new Promise((ok, no) => { setTimeout(() => no(new Error('seek timed out')), 30000);
			v.onseeked = () => setTimeout(() => ok({T: v.currentTime, Shown: shown()}), 200); v.currentTime = %g; })`, t), &at); err != nil {
			return fmt.Errorf("seek to %g: %w", t, err)
		}
		log.Printf("seek to %.1f s, the picture is second %d", t, at.Shown)
		if at.T != t || at.Shown != int(t) {
			return fmt.Errorf("seek to %g landed on %+v", t, at)
		}
	}
	// The far seek must have come from a Range request, not from a download of
	// everything before it.
	far := false
	c.mu.Lock()
	for _, r := range c.video {
		log.Print("  ", r)
		far = far || (strings.HasPrefix(r, "206 bytes ") && !strings.HasPrefix(r, "206 bytes 0-"))
	}
	c.mu.Unlock()
	if !far {
		return fmt.Errorf("no 206 answer from the middle of the file")
	}
	log.Print("PLAY PASS")
	return nil
}

// cdp is a minimal DevTools client for one page.
type cdp struct {
	ws    *websocket.Conn
	mu    sync.Mutex
	id    int
	wait  map[int]chan reply
	video []string // status and Content-Range of each /video answer
}

type reply struct {
	res json.RawMessage
	err string
}

func dial(base string) (*cdp, error) {
	resp, err := http.Get(base + "/json/list")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var pages []struct{ Type, WebSocketDebuggerURL string }
	if err := json.Unmarshal(b, &pages); err != nil {
		return nil, err
	}
	for _, p := range pages {
		if p.Type != "page" {
			continue
		}
		ws, err := websocket.Dial(p.WebSocketDebuggerURL, "", "http://127.0.0.1")
		if err != nil {
			return nil, err
		}
		ws.MaxPayloadBytes = 64 << 20
		c := &cdp{ws: ws, wait: map[int]chan reply{}}
		go c.read()
		return c, nil
	}
	return nil, fmt.Errorf("no page in %s", b)
}

func (c *cdp) read() {
	for {
		var m struct {
			ID     int
			Result json.RawMessage
			Error  *struct{ Message string }
			Method string
			Params struct {
				Response struct {
					URL     string
					Status  int
					Headers map[string]string
				}
			}
		}
		if err := websocket.JSON.Receive(c.ws, &m); err != nil {
			return
		}
		c.mu.Lock()
		if r := m.Params.Response; m.Method == "Network.responseReceived" && strings.Contains(r.URL, "/video?") {
			c.video = append(c.video, fmt.Sprintf("%d %s", r.Status, r.Headers["Content-Range"]))
		}
		if ch, ok := c.wait[m.ID]; ok && m.Method == "" {
			r := reply{res: m.Result}
			if m.Error != nil {
				r.err = m.Error.Message
			}
			delete(c.wait, m.ID)
			ch <- r
		}
		c.mu.Unlock()
	}
}

func (c *cdp) call(method string, params any) (json.RawMessage, error) {
	if params == nil {
		params = map[string]any{}
	}
	ch := make(chan reply, 1)
	c.mu.Lock()
	c.id++
	id := c.id
	c.wait[id] = ch
	c.mu.Unlock()
	if err := websocket.JSON.Send(c.ws, map[string]any{"id": id, "method": method, "params": params}); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		if r.err != "" {
			return nil, fmt.Errorf("%s: %s", method, r.err)
		}
		return r.res, nil
	case <-time.After(60 * time.Second):
		return nil, fmt.Errorf("%s: timeout", method)
	}
}

// eval runs a JS expression, awaits it and decodes its value into v.
func (c *cdp) eval(expr string, v any) error {
	b, err := c.call("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		return err
	}
	var r struct {
		Result           struct{ Value json.RawMessage }
		ExceptionDetails *struct {
			Text      string
			Exception struct{ Description string }
		}
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return err
	}
	if e := r.ExceptionDetails; e != nil {
		return fmt.Errorf("%s %s", e.Text, e.Exception.Description)
	}
	return json.Unmarshal(r.Result.Value, v)
}
