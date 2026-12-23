package artwork

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

func solid(w, h int, c color.Color) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(c), image.Point{}, draw.Src)
	return img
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

func TestHalfBlockShowsTheColours(t *testing.T) {
	lines := HalfBlock(solid(64, 64, color.RGBA{1, 22, 203, 255}), 4, 2)
	if want := "\x1b[38;2;1;22;203;48;2;1;22;203m▀"; len(lines) != 2 || !bytes.HasPrefix([]byte(lines[0]), []byte(want)) {
		t.Errorf("HalfBlock = %q", lines)
	}
	if HalfBlock(nil, 4, 2) != nil {
		t.Error("no image should draw nothing")
	}
}
