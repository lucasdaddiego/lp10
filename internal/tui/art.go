package tui

import (
	"image"
	"os"
	"strings"
	"time"

	"github.com/charmbracelet/colorprofile"

	"github.com/lucasdaddiego/lp10/internal/artwork"
	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// coverMode is how this terminal can draw a cover.
type coverMode int

const (
	coverNone   coverMode = iota // too few colours: the pattern stays
	coverBlocks                  // two pixels a cell, in colour
	coverPixels                  // the real image (Kitty graphics)
)

// kittyImageID names the one image lp10 keeps in the terminal.
const kittyImageID = 1981

// detectCoverMode goes by the environment: a terminal cannot be asked before
// Bubble Tea holds it. Ghostty and kitty draw real pixels. Their variables
// say little alone, though: a multiplexer inherits them without passing
// images through, and so does any terminal started from their shell (VS
// Code's from `code .`), which would show the placeholder cells as rows of
// stray glyphs. So whatever names itself as something else gets blocks. So
// does a profile short of true colour: the image's number rides a 24-bit
// foreground, which the renderer would round to a palette entry.
func detectCoverMode(env func(string) string, profile colorprofile.Profile) coverMode {
	term, program := strings.ToLower(env("TERM")), strings.ToLower(env("TERM_PROGRAM"))
	own := program == "ghostty" || program == "kitty"
	switch {
	case profile < colorprofile.ANSI256:
		return coverNone
	case profile < colorprofile.TrueColor:
		return coverBlocks
	case env("TMUX") != "", env("ZELLIJ") != "", strings.HasPrefix(term, "screen"), strings.HasPrefix(term, "tmux"):
		return coverBlocks
	case program != "" && !own: // vscode, Apple_Terminal, iTerm.app, WezTerm, zed, …
		return coverBlocks
	case own, env("KITTY_WINDOW_ID") != "", env("GHOSTTY_RESOURCES_DIR") != "", env("GHOSTTY_BIN_DIR") != "",
		strings.Contains(term, "kitty"), strings.Contains(term, "ghostty"):
		return coverPixels
	}
	return coverBlocks
}

func terminalCoverMode() coverMode {
	return detectCoverMode(os.Getenv, colorprofile.Detect(os.Stdout, os.Environ()))
}

// artKey is everything the drawn cover depends on.
type artKey struct {
	url          string
	w, h         int
	cellW, cellH int
	pixels       bool // the real image, not blocks standing in for it
}

// coverSettle is how long the window must keep its size before the real
// image is made for it. Scaling and encoding one takes tens of milliseconds
// on the update loop and megabytes on the wire: a dragged window edge asks
// for a new size many times a second, and blocks cost next to nothing.
const coverSettle = 200 * time.Millisecond

// coverArt draws the cover into w×h cells, whole and undistorted, or returns
// nil when there is none to draw. The result is kept until the cover or the
// size changes; an image for the terminal itself waits in m.kittyTx.
func (m *model) coverArt(w, h int) []string {
	img := m.now.cover
	if img == nil || m.now.pb == nil || m.covers == coverNone {
		return nil
	}
	pixels := m.covers == coverPixels && time.Since(m.resizedAt) >= coverSettle
	key := artKey{m.now.coverURL, w, h, m.cellW, m.cellH, pixels}
	if m.artLines != nil && m.artKey == key {
		return m.artLines
	}
	var lines []string
	if pixels {
		var tx string
		if tx, lines = artwork.KittyImage(img, w, h, kittyImageID, w*m.cellW, h*m.cellH); lines != nil {
			m.kittyTx = tx
		}
	}
	if lines == nil {
		lines = m.blockCover(img, w, h)
	}
	m.artKey, m.artLines = key, lines
	return lines
}

// blockCover draws img in half blocks, centred in w×h cells at its own shape.
func (m *model) blockCover(img image.Image, w, h int) []string {
	b := img.Bounds()
	if b.Dx() <= 0 || b.Dy() <= 0 {
		return nil
	}
	shape := float64(b.Dx()) / float64(b.Dy()) * m.cellAspect() // columns per row
	cw, ch := w, max(int(float64(w)/shape+0.5), 1)
	if ch > h {
		cw, ch = min(max(int(float64(h)*shape+0.5), 1), w), h
	}
	left, right := spaces((w-cw)/2), spaces(w-cw-(w-cw)/2)
	out := make([]string, 0, h)
	for range (h - ch) / 2 {
		out = append(out, spaces(w))
	}
	for _, ln := range artwork.HalfBlock(img, cw, ch) {
		out = append(out, left+ln+right)
	}
	for len(out) < h {
		out = append(out, spaces(w))
	}
	return out
}

// cellAspect is a cell's height over its width; about 2 when the terminal
// does not say.
func (m *model) cellAspect() float64 {
	if m.cellW > 0 && m.cellH > 0 {
		return float64(m.cellH) / float64(m.cellW)
	}
	return 2
}

// motif returns the cached art block, recomputing only when (w,h,frame) changes.
func (m *model) motif(w, h int) []string {
	m.motifLive = true // the animated plasma is actually on screen this frame
	key := [3]int{w, h, m.frame}
	if m.motifBlk == nil || m.motifKey != key {
		m.motifBlk = m.sty.motifBlock(w, h, m.frame)
		m.motifKey = key
	}
	return m.motifBlk
}

// artColumn renders the art panel: the cover when Spotify gave one, the
// plasma pattern for anything else that plays (it freezes when paused), and
// the pulsing arcs while (re)connecting.
func (m *model) artColumn(s protocol.Snapshot, w, h int) []string {
	if !s.Connected {
		m.searchLive = true // keep the frame clock ticking so the arcs keep pulsing
		return m.sty.searchBox(w, h, m.frame)
	}
	if art := m.coverArt(w, h); art != nil {
		return art
	}
	return m.motif(w, h)
}
