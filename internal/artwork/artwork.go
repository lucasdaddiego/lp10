// Package artwork fetches the album cover Spotify names and rasterizes it for
// the terminal: true pixels through the Kitty graphics protocol (KittyImage),
// or a 24-bit half-block raster (HalfBlock) that needs only colour. Half-block
// paints each cell's top pixel as the foreground and its bottom pixel as the
// background of a ▀, so one text row shows two image rows.
package artwork

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg" // register the decoders image.Decode uses
	_ "image/png"  // ""
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

const (
	// maxArtBytes bounds a cover download; Spotify's are a few tens of KB.
	maxArtBytes = 8 << 20
	// maxArtPixels bounds the decoded size: a tiny crafted file can declare
	// enormous dimensions and force a multi-GB pixel buffer.
	maxArtPixels = 16 << 20
)

// ErrNoCover marks an answer that is final: the address has no image lp10
// can draw — not https, refused by the server, too large, not an image. Asking
// again would end the same way. Every other error from Get is the network's
// (no route, a timeout, a server fault), and a later try may succeed.
var ErrNoCover = errors.New("art: no cover")

// client fetches covers. The URL comes from Spotify's API over TLS, and only
// https is followed.
var client = &http.Client{
	Timeout: 20 * time.Second,
	CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 3 {
			return fmt.Errorf("%w: refused redirect", ErrNoCover)
		}
		return nil
	},
}

// Get fetches and decodes the cover at an https URL.
func Get(ctx context.Context, url string) (image.Image, error) {
	if !strings.HasPrefix(url, "https://") {
		return nil, fmt.Errorf("%w: not an https address", ErrNoCover)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch c := resp.StatusCode; {
	case c >= 500, c == http.StatusRequestTimeout, c == http.StatusTooManyRequests:
		return nil, fmt.Errorf("art: HTTP %d", c) // the server's trouble, not the address's
	case c != http.StatusOK:
		return nil, fmt.Errorf("%w: HTTP %d", ErrNoCover, c)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxArtBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxArtBytes {
		return nil, fmt.Errorf("%w: too large", ErrNoCover)
	}
	return decode(raw)
}

// decode checks an image's declared size from its header before decoding it
// whole, and converts to RGBA once, off the render path.
func decode(raw []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoCover, err)
	}
	// By division, so hostile dimensions cannot overflow before the check.
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxArtPixels/cfg.Height {
		return nil, fmt.Errorf("%w: %dx%d is out of bounds", ErrNoCover, cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoCover, err)
	}
	return rgbaOf(img), nil
}

// HalfBlock rasterizes img into a wCells×hCells grid of upper-half-block glyphs.
// Each cell's foreground is the image's top pixel and its background the bottom
// pixel, so the cell shows two stacked image rows. The result has hCells lines,
// each exactly wCells display columns wide (the trailing reset is zero-width).
// Emits 24-bit SGR — use only on a truecolor terminal.
func HalfBlock(img image.Image, wCells, hCells int) []string {
	if img == nil || wCells <= 0 || hCells <= 0 {
		return nil
	}
	px := downscale(img, wCells, hCells*2)
	lines := make([]string, hCells)
	var b strings.Builder
	for cy := range hCells {
		b.Reset()
		b.Grow(wCells*43 + 4) // worst-case six 3-digit channels + SGR + glyph
		for cx := range wCells {
			tr, tg, tb := rgbAt(px, cx, cy*2)
			br, bg, bb := rgbAt(px, cx, cy*2+1)
			b.WriteString("\x1b[38;2;")
			writeByteDecimal(&b, tr)
			b.WriteByte(';')
			writeByteDecimal(&b, tg)
			b.WriteByte(';')
			writeByteDecimal(&b, tb)
			b.WriteString(";48;2;")
			writeByteDecimal(&b, br)
			b.WriteByte(';')
			writeByteDecimal(&b, bg)
			b.WriteByte(';')
			writeByteDecimal(&b, bb)
			b.WriteString("m▀")
		}
		b.WriteString("\x1b[0m")
		lines[cy] = b.String()
	}
	return lines
}

// writeByteDecimal appends v without a temporary strconv/fmt buffer. HalfBlock
// calls it six times per terminal cell, so keeping it allocation-free removes
// formatting overhead from the one-time cover rasterization path.
func writeByteDecimal(b *strings.Builder, v uint8) {
	if v >= 100 {
		b.WriteByte('0' + v/100)
	}
	if v >= 10 {
		b.WriteByte('0' + v/10%10)
	}
	b.WriteByte('0' + v%10)
}

func rgbAt(px *image.RGBA, x, y int) (uint8, uint8, uint8) {
	i := px.PixOffset(x, y)
	return px.Pix[i], px.Pix[i+1], px.Pix[i+2]
}

// rgbaOf returns img as a zero-based *image.RGBA, converting only when it is
// not one already: reading pixels through image.Image.At costs an allocation
// each.
func rgbaOf(img image.Image) *image.RGBA {
	if r, ok := img.(*image.RGBA); ok && r.Rect.Min == (image.Point{}) {
		return r
	}
	b := img.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Rect, img, b.Min, draw.Src)
	return dst
}

// downscale resamples src to w×h by box averaging (area resampling): every
// destination cell averages the source pixels that fall within it. This is
// only ever used to shrink (cover → a small cell grid), where box averaging
// gives clean results with no dependency. Each source pixel is visited once.
func downscale(src image.Image, w, h int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || sw <= 0 || sh <= 0 {
		return dst
	}
	s := rgbaOf(src)
	for dy := range h {
		y0 := dy * sh / h
		y1 := (dy + 1) * sh / h
		if y1 <= y0 {
			y1 = y0 + 1
		}
		for dx := range w {
			x0 := dx * sw / w
			x1 := (dx + 1) * sw / w
			if x1 <= x0 {
				x1 = x0 + 1
			}
			var rs, gs, bs, n uint64
			for yy := y0; yy < y1; yy++ {
				row := s.Pix[yy*s.Stride+x0*4 : yy*s.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					rs += uint64(row[i]) * 257 // *257 == the 16-bit value At().RGBA() yielded
					gs += uint64(row[i+1]) * 257
					bs += uint64(row[i+2]) * 257
					n++
				}
			}
			if n == 0 {
				n = 1
			}
			o := dst.PixOffset(dx, dy)
			dst.Pix[o] = uint8((rs / n) >> 8)
			dst.Pix[o+1] = uint8((gs / n) >> 8)
			dst.Pix[o+2] = uint8((bs / n) >> 8)
			dst.Pix[o+3] = 0xff
		}
	}
	return dst
}

// Dominant picks a representative *vivid* colour from img, for tinting the UI to
// the album. It samples a downscaled copy into a saturation-weighted hue
// histogram (so a small splash of strong colour can win over a large muddy
// background) and returns the weighted-average colour of the most prominent hue.
// Pixels that are near-black, near-white, or washed-out carry no usable hue and
// are skipped. Reports ok=false when nothing vivid remains (e.g. a greyscale
// cover), so the caller keeps its default accent rather than tinting to mud.
func Dominant(img image.Image) (color.RGBA, bool) {
	if img == nil {
		return color.RGBA{}, false
	}
	const (
		grid    = 48 // sample resolution (box-averaged, so detail below this blends)
		buckets = 24 // hue bins (15° each)
	)
	px := downscale(img, grid, grid)
	var weight, rs, gs, bs [buckets]float64
	for y := range grid {
		for x := range grid {
			r, g, b := rgbAt(px, x, y)
			h, s, l := RGBToHSL(r, g, b)
			if l < 0.12 || l > 0.92 || s < 0.18 {
				continue // no meaningful hue: would only bias the average toward grey
			}
			bk := int(h/360*buckets) % buckets // h ∈ [0,360) ⇒ bk ∈ [0,buckets)
			w := s * (1 - math.Abs(2*l-1))     // favour saturated mid-tones
			weight[bk] += w
			rs[bk] += float64(r) * w
			gs[bk] += float64(g) * w
			bs[bk] += float64(b) * w
		}
	}
	best := 0
	for i := 1; i < buckets; i++ {
		if weight[i] > weight[best] {
			best = i
		}
	}
	if weight[best] == 0 {
		return color.RGBA{}, false
	}
	w := weight[best]
	return color.RGBA{
		R: uint8(rs[best]/w + 0.5), // round (the average is in [0,255])
		G: uint8(gs[best]/w + 0.5),
		B: uint8(bs[best]/w + 0.5),
		A: 0xff,
	}, true
}

// RGBToHSL converts an 8-bit RGB triple to hue (0–360°), saturation, lightness
// (both 0–1). Dominant bins pixels by it and the TUI
// tints its meters with it.
func RGBToHSL(r, g, b uint8) (h, s, l float64) {
	rf, gf, bf := float64(r)/255, float64(g)/255, float64(b)/255
	maxc := max(rf, gf, bf)
	minc := min(rf, gf, bf)
	l = (maxc + minc) / 2
	d := maxc - minc
	if d == 0 {
		return 0, 0, l // grey
	}
	if l > 0.5 {
		s = d / (2 - maxc - minc)
	} else {
		s = d / (maxc + minc)
	}
	switch maxc {
	case rf:
		h = math.Mod((gf-bf)/d, 6)
	case gf:
		h = (bf-rf)/d + 2
	default:
		h = (rf-gf)/d + 4
	}
	if h *= 60; h < 0 {
		h += 360
	}
	return h, s, l
}
