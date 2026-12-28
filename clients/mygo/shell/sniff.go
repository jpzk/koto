package shell

import "bytes"

// imageSigs are the WHATWG mime-sniff image signatures for the types the
// composer accepts, matched the way net/http.DetectContentType does
// (pattern & mask). Kept here so the wasm build does not link net/http.
var imageSigs = []struct {
	pat, mask []byte
	mime      string
}{
	{[]byte("\x89PNG\x0D\x0A\x1A\x0A"), nil, "image/png"},
	{[]byte("\xFF\xD8\xFF"), nil, "image/jpeg"},
	{[]byte("GIF87a"), nil, "image/gif"},
	{[]byte("GIF89a"), nil, "image/gif"},
	{[]byte("RIFF\x00\x00\x00\x00WEBPVP"), []byte("\xFF\xFF\xFF\xFF\x00\x00\x00\x00\xFF\xFF\xFF\xFF\xFF\xFF"), "image/webp"},
}

// sniffImage returns the image mime for data's leading bytes, or
// "application/octet-stream" for anything else.
func sniffImage(data []byte) string {
	if len(data) > 512 {
		data = data[:512]
	}
	for _, s := range imageSigs {
		if len(data) < len(s.pat) {
			continue
		}
		if s.mask == nil {
			if bytes.HasPrefix(data, s.pat) {
				return s.mime
			}
			continue
		}
		ok := true
		for i, p := range s.pat {
			if data[i]&s.mask[i] != p {
				ok = false
				break
			}
		}
		if ok {
			return s.mime
		}
	}
	return "application/octet-stream"
}
