package tui

import (
	"math"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

// Every pen in the penSet must reproduce its source style byte-for-byte — that
// is the entire contract that lets the render path use two concats instead of a
// Style.Render. Under lipgloss v2 Style.Render is profile-independent (the
// program's renderer downsamples for the terminal), so a single sweep pins it.
// Samples include the empty string, unicode glyphs, and text with spaces (the
// padded button labels).
func TestPenMatchesStyleRender(t *testing.T) {
	samples := []string{"", "x", "play", " padded ", "●", "━━━", "▶ Playing", "Everything In Its Right Place", "漢字"}
	th := newTheme()
	ps := th.pens()
	pairs := []struct {
		name string
		st   lipgloss.Style
		p    pen
	}{
		{"acc", th.sAcc, ps.acc},
		{"accB", th.sAcc.Bold(true), ps.accB},
		{"bri", th.sBri, ps.bri},
		{"txt", th.sTxt, ps.txt},
		{"dim", th.sDim, ps.dim},
		{"dmr", th.sDmr, ps.dmr},
		{"warn", stWarn, ps.warn},
		{"warnB", stWarn.Bold(true), ps.warnB},
		{"red", stRed, ps.red},
		{"segOn", th.segOn, ps.segOn},
		{"warmKnob", th.warmKnob, ps.warmKnob},
		{"coolKnob", th.coolKnob, ps.coolKnob},
		{"border", lipgloss.NewStyle().Foreground(th.border), ps.border},
	}
	for _, pr := range pairs {
		for _, s := range samples {
			if got, want := pr.p.render(s), pr.st.Render(s); got != want {
				t.Errorf("pen %s(%q): %q != Render %q", pr.name, s, got, want)
			}
		}
	}
	// brand pens against sourceStyle, plus the accent fallback
	for _, n := range brandNames {
		if got, want := ps.brandPen(n).render(n), sourceStyle(th, n).Render(n); got != want {
			t.Errorf("brand %s: %q != %q", n, got, want)
		}
	}
	if got, want := ps.brandPen("Nope").render("z"), th.sAcc.Render("z"); got != want {
		t.Errorf("brand fallback: %q != %q", got, want)
	}
	// the pre-rendered meter cells
	if got, want := ps.mHead, th.head.Render("●"); got != want {
		t.Errorf("mHead %q != %q", got, want)
	}
	if got, want := ps.mTrack, th.track.Render("─"); got != want {
		t.Errorf("mTrack %q != %q", got, want)
	}
	for i := range th.fill {
		if got, want := ps.mFill[i], th.fill[i].Render("━"); got != want {
			t.Errorf("mFill[%d] %q != %q", i, got, want)
		}
	}
	// and the cache is stable: same set every call
	if th.pens() != ps {
		t.Error("pens() should return the cached set")
	}
}

// refLineMeter is the ORIGINAL meter implementation — one Style.Render per cell
// — kept as the independent reference the cached-cell paths are pinned against.
func refLineMeter(th *theme, frac float64, cells int, fill []lipgloss.Style, head lipgloss.Style) string {
	if cells <= 0 {
		return ""
	}
	frac = clampF(frac)
	h := int(math.Round(frac * float64(cells)))
	var b strings.Builder
	for i := range cells {
		switch {
		case i == h-1 || (h == 0 && i == 0):
			b.WriteString(head.Render("●"))
		case i < h-1:
			b.WriteString(fill[rampIdx(len(fill), i, h)].Render("━"))
		default:
			b.WriteString(th.track.Render("─"))
		}
	}
	return b.String()
}

// lineMeter (cached cells) must equal the per-cell-Render reference — the
// cached path can never drift from what a fresh render would paint.
func TestLineMeterMatchesPerCellReference(t *testing.T) {
	for _, th := range []*theme{newThemeFor(true), newThemeFor(false)} {
		for _, cells := range []int{0, 1, 2, 5, 24, 60} {
			for _, frac := range []float64{-0.5, 0, 0.01, 0.42, 0.99, 1, 1.5} {
				if got, want := th.lineMeter(frac, cells), refLineMeter(th, frac, cells, th.fill, th.head); got != want {
					t.Errorf("lineMeter(%v,%d) diverged from the per-cell reference", frac, cells)
				}
			}
		}
	}
}
