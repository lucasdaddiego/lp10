package artwork

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func solid(w, h int, c color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
}

// pngSized is a PNG whose header declares w×h, checksum and all, over the
// pixel data of an 8×8 one: the header is believed until the pixels are read.
func pngSized(w, h uint32) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, solid(8, 8, color.RGBA{200, 10, 10, 255}))
	raw := buf.Bytes()
	// 8 signature, 4 length, then "IHDR" + 13 bytes of data + their CRC
	binary.BigEndian.PutUint32(raw[16:], w)
	binary.BigEndian.PutUint32(raw[20:], h)
	binary.BigEndian.PutUint32(raw[29:], crc32.ChecksumIEEE(raw[12:29]))
	return raw
}

// A cover is fetched over https and decoded; anything else is an error, never
// a panic or an unbounded read.
func TestGet(t *testing.T) {
	var body []byte
	status := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write(body)
	}))
	defer srv.Close()
	old := client
	client = srv.Client()
	defer func() { client = old }()

	var buf bytes.Buffer
	_ = png.Encode(&buf, solid(8, 8, color.RGBA{200, 10, 10, 255}))
	body = buf.Bytes()
	if img, err := Get(context.Background(), srv.URL); err != nil || img.Bounds().Dx() != 8 {
		t.Fatalf("Get = %v, %v", img, err)
	}
	if _, err := Get(context.Background(), "http://127.0.0.1/x"); err == nil {
		t.Error("a plain http address was fetched")
	}
	huge := append([]byte(nil), body...)
	copy(huge[16:24], []byte{0x7f, 0xff, 0xff, 0xff, 0x7f, 0xff, 0xff, 0xff}) // declared size
	for _, bad := range [][]byte{nil, []byte("<html>"), huge} {
		body = bad
		if _, err := Get(context.Background(), srv.URL); err == nil {
			t.Errorf("a bad cover of %d bytes decoded", len(bad))
		}
	}
	status = http.StatusNotFound
	if _, err := Get(context.Background(), srv.URL); err == nil {
		t.Error("a 404 is not a cover")
	}
}

// The bounds are lp10's own: a header that passes the decoder's checks and
// declares more pixels than maxArtPixels is refused before any are decoded,
// and a body is read no further than maxArtBytes.
func TestGetBounds(t *testing.T) {
	if _, err := decode(pngSized(5000, 5000)); err == nil || !strings.Contains(err.Error(), "5000x5000 is out of bounds") {
		t.Errorf("a 25-megapixel header: %v, want it refused as out of bounds", err)
	}

	sent := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chunk := make([]byte, 1<<20)
		for sent < 3*maxArtBytes {
			n, err := w.Write(chunk)
			sent += n
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	old := client
	client = srv.Client()
	defer func() { client = old }()
	if _, err := Get(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("an endless body: %v, want it refused as too large", err)
	}
}

// What is final and what is worth another try: the TUI asks again only for a
// cover the network kept away (ErrNoCover marks the rest).
func TestGetTellsARefusalFromAFault(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/moved" {
			http.Redirect(w, r, "http://127.0.0.1:1/plain", http.StatusFound)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte("<html>"))
	}))
	old := client
	client = srv.Client() // trusts the test certificate; the redirect rule is lp10's
	client.CheckRedirect = old.CheckRedirect
	defer func() { client = old }()

	final := func(what, url string, want bool) {
		t.Helper()
		_, err := Get(context.Background(), url)
		if err == nil || errors.Is(err, ErrNoCover) != want {
			t.Errorf("%s: %v; final = %v, want %v", what, err, errors.Is(err, ErrNoCover), want)
		}
	}
	final("not https", "http://127.0.0.1:1/x", true)
	final("not an image", srv.URL, true)
	// A cover address that sends the fetch to plain http is not followed: the
	// refusal comes from lp10, before any request leaves over http.
	if _, err := Get(context.Background(), srv.URL+"/moved"); err == nil || !strings.Contains(err.Error(), "refused redirect") {
		t.Errorf("a redirect to http: %v, want it refused", err)
	}
	final("a redirect to http", srv.URL+"/moved", true)
	status = http.StatusNotFound
	final("404", srv.URL, true)
	for _, status = range []int{http.StatusInternalServerError, http.StatusServiceUnavailable, http.StatusTooManyRequests} {
		final(http.StatusText(status), srv.URL, false)
	}
	srv.Close()
	final("nobody answers", srv.URL, false)
}

func TestHalfBlockShowsTheColours(t *testing.T) {
	lines := HalfBlock(solid(64, 64, color.RGBA{1, 22, 203, 255}), 4, 2)
	if want := "\x1b[38;2;1;22;203;48;2;1;22;203m▀"; len(lines) != 2 || !bytes.HasPrefix([]byte(lines[0]), []byte(want)) {
		t.Errorf("HalfBlock = %q", lines)
	}
	if HalfBlock(nil, 4, 2) != nil {
		t.Error("no image should draw nothing")
	}
}
