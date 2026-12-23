// The shared rows (view.go) and the player's (player.go).

package tui

import (
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// A second attempt reads "reconnecting (2)…" in the header; a tiny width
// drives the device-name budget below its floor without a panic.
func TestHeaderRowReconnecting(t *testing.T) {
	st := protocol.NewState()
	st.StartConnection()
	st.StartConnection() // attempts -> 2, still disconnected
	m, _, _ := modelWith(st)
	if got := stripANSI(m.headerRow(m.st.Snap(), time.Now(), 80)); !strings.Contains(got, "● reconnecting (2)…") {
		t.Errorf("disconnected header should read reconnecting: %q", got)
	}
	_ = m.headerRow(m.st.Snap(), time.Now(), 12)
}

// Partial metadata (Bluetooth, AirPlay): a missing title reads "—", and a
// missing artist or album takes no row.
func TestSongLinesPartialMetadata(t *testing.T) {
	m, _, _ := makeModel(t)
	for _, c := range []struct {
		g    song
		want string
	}{
		{song{artist: "A", album: "Al"}, "—|A|Al"},
		{song{title: "T", album: "Only"}, "T|Only"},
		{song{title: "T"}, "T"},
		{song{}, "—"},
	} {
		if got := clean(strings.Join(m.songLines(&c.g, 40), "|")); got != c.want {
			t.Errorf("songLines(%+v) = %q, want %q", c.g, got, c.want)
		}
	}
	if got := m.songLines(&song{title: "T", album: "Only"}, 40)[1]; !strings.Contains(got, spotifySearch("Only")) {
		t.Errorf("the album should be a link: %q", got)
	}
}

// A connected error shows its friendly reason in the player, whatever it
// shows, and leaves after ErrorDisplayDuration.
func TestPlayerErrorLine(t *testing.T) {
	for _, st := range []*protocol.State{playingState(), idleState()} {
		st.Note("dial tcp: connection refused")
		for _, sz := range [][2]int{{20, 64}, {40, 120}} {
			m, _, _ := modelWith(st)
			m.rows, m.cols = sz[0], sz[1]
			if !strings.Contains(clean(render(t, m)), "the device refused the connection") {
				t.Errorf("%v should show the reason", sz)
			}
			late := m.windowRows(time.Now().Add(ErrorDisplayDuration+time.Second), m.cols-2*margin)
			if strings.Contains(clean(strings.Join(late, "\n")), "refused") {
				t.Errorf("%v: an aged error should leave the player", sz)
			}
		}
	}
}

// Every footer width gets the widest hint that fits, right-aligned and exactly
// W wide; only below the narrowest hint is it clipped.
func TestFooterFitsW(t *testing.T) {
	m, _, _ := makeModel(t)
	for _, ladder := range [][]string{playerHints, playerHintsPicked, playerHintsNoList, playerHintsRare, playerHintsNoSeek, playerHintsAway, eqHints, helpFeet[:1]} {
		for W := 1; W <= 130; W++ {
			got := m.footer(ladder, W)
			if visWidth(got) != W {
				t.Fatalf("W=%d: footer width %d", W, visWidth(got))
			}
			want := Clip(ladder[len(ladder)-1], W)
			for _, h := range ladder {
				if DispW(h) <= W {
					want = h
					break
				}
			}
			if hint := strings.TrimSpace(stripANSI(got)); hint != strings.TrimSpace(want) {
				t.Errorf("W=%d: %q, want %q", W, hint, want)
			}
		}
	}
}

// A row that measures wider than the window is clipped to it: one that
// wrapped would push every row below it down.
func TestFillWindowClipsOverWideRows(t *testing.T) {
	th := newTheme()
	const W = 56
	rows := []string{"", strings.Repeat("x", W+15), th.sBri.Render(strings.Repeat("y", W+3)), "short"}
	for i, ln := range strings.Split(fillWindow(rows, W), "\n") {
		if w := lipgloss.Width(ln); w != W+2*margin {
			t.Errorf("row %d width %d, want %d: %q", i, w, W+2*margin, clean(ln))
		}
	}
}

// Under every other view one row keeps the song in sight; a window too short
// for it, or with nothing on, gives the rows back.
func TestNowBar(t *testing.T) {
	m, st, _ := makeModel(t)
	m.rows, m.cols = 30, 100
	for _, v := range []view{viewSearch, viewEQ, viewDiag, viewHelp} {
		m.view = v
		if out := clean(render(t, m)); !hasRow(out, GL["play"]+" De Música Ligera — Soda Stereo", "vol 44%") {
			t.Errorf("%s lacks the bar:\n%s", viewNames[v], out)
		}
	}
	m.view = viewEQ
	m.rows = barMinRows - 1
	if out := clean(render(t, m)); strings.Contains(out, "De Música Ligera") {
		t.Error("a short window should have no bar")
	}
	m.rows = 30
	st.ApplyStatus("BT", false, 44, false)
	if out := clean(render(t, m)); m.barOn || strings.Contains(out, "vol 44%") {
		t.Error("with nothing on there should be no bar")
	}
}
