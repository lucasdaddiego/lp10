// The player's arrows pick a song from "Up next" and enter skips to it; the
// mouse wheel is no arrow key.

package tui

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// pickModel is a player with count songs up next: "Next B", "Next C", ...
func pickModel(t *testing.T, count int) (*model, *protocol.State, *fakeSpotify, time.Time) {
	t.Helper()
	m, st, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Mid Song"), true, 61000)
	var next []string
	for i := range count {
		c := string(rune('B' + i))
		next = append(next, apiSong(c, "Next "+c))
	}
	f.next = strings.Join(next, ",")
	now := look(m, time.Now())
	render(t, m)
	return m, st, f, now
}

func pickedRow(t *testing.T, m *model) string {
	t.Helper()
	return frameRowWith(clean(render(t, m)), "▸ ")
}

func TestArrowsPickFromUpNext(t *testing.T) {
	m, st, f, _ := pickModel(t, 4)
	if row := pickedRow(t, m); row != "" {
		t.Fatalf("picked before a key: %q", row)
	}
	vol := st.Snap().Vol
	for _, step := range []struct {
		key  keyKind
		want string
	}{
		{kDown, "Next B"}, {kDown, "Next C"}, {kUp, "Next B"}, {kUp, ""}, // up from the first lets go
		{kUp, "Next B"}, {kDown, "Next C"}, {kDown, "Next D"}, {kDown, "Next E"}, {kDown, "Next E"}, // the end holds
		{kEsc, ""},
	} {
		m.key(ke(step.key))
		row := pickedRow(t, m)
		if (step.want == "") != (row == "") || !strings.Contains(row, step.want) {
			t.Fatalf("after key %v: picked row %q, want %q", step.key, row, step.want)
		}
	}
	if st.Snap().Vol != vol {
		t.Errorf("the arrows moved the volume: %d -> %d", vol, st.Snap().Vol)
	}
	if f.skips != 0 {
		t.Errorf("picking sent %d skips", f.skips)
	}
	m.key(ke(kDown))
	if foot := frameRowWith(clean(render(t, m)), "enter skip to this song"); foot == "" {
		t.Error("with a song picked the footer should say what enter does")
	}
}

// Enter sends "next" to this LP10 once for each song up to the picked one.
func TestEnterSkipsToThePickedSong(t *testing.T) {
	m, st, f, now := pickModel(t, 5)
	for range 3 {
		m.key(ke(kDown))
	}
	playing := st.Snap().Playing
	m.key(ke(kEnter))
	if !strings.Contains(m.notice, "skipping to Next D") || !m.search.sending {
		t.Errorf("on enter: notice %q, sending %v", m.notice, m.search.sending)
	}
	flush(m)
	if f.skips != 3 || len(f.took(&f.plays)) != 0 {
		t.Errorf("sent %d skips and %v plays, want 3 and none", f.skips, f.plays)
	}
	if m.search.sending || !strings.Contains(m.notice, "skipped to Next D") || m.now.pickURI != "" {
		t.Errorf("after the jump: sending %v, notice %q, picked %q", m.search.sending, m.notice, m.now.pickURI)
	}
	if st.Snap().Playing != playing {
		t.Error("enter on a picked song should not toggle play")
	}
	// the tunnel names the song at once: it is the one three rows down, and
	// the list goes on from there without waiting for Spotify
	st.ApplyTrackField(protocol.FieldTitle, "Next D")
	m.nowTick(st.Snap(), now.Add(time.Second))
	if m.now.pb == nil || m.now.pb.Track.Name != "Next D" || len(m.now.next) != 2 || m.now.next[0].Name != "Next E" {
		t.Errorf("after the new title: %+v, next %+v", m.now.pb, m.now.next)
	}
	// with nothing picked enter is play / pause
	render(t, m)
	m.key(ke(kEnter))
	if st.Snap().Playing == playing || f.skips != 3 {
		t.Errorf("enter with nothing picked: playing %v, %d skips", st.Snap().Playing, f.skips)
	}
}

// The count comes from the list as it is at the jump, not as it was drawn.
func TestJumpCountsOnAFreshList(t *testing.T) {
	m, _, f, _ := pickModel(t, 4)
	m.key(ke(kDown))
	m.key(ke(kDown)) // Next C, two away
	f.next = apiSong("X", "Queued On The Phone") + "," + f.next
	m.key(ke(kEnter))
	flush(m)
	if f.skips != 3 {
		t.Errorf("a song was queued before it: %d skips, want 3", f.skips)
	}

	m, _, f, _ = pickModel(t, 4)
	m.key(ke(kDown))
	f.next = apiSong("X", "Another Playlist")
	m.key(ke(kEnter))
	flush(m)
	if f.skips != 0 || !strings.Contains(m.notice, "no longer up next") {
		t.Errorf("the song is gone: %d skips, notice %q", f.skips, m.notice)
	}
}

// The pick stays on its song while the list moves up, and a song that has
// left the list is not swapped for a pause.
func TestPickFollowsItsSong(t *testing.T) {
	m, st, f, now := pickModel(t, 4)
	m.key(ke(kDown))
	m.key(ke(kDown))
	st.ApplyTrackField(protocol.FieldTitle, "Next B")
	m.nowTick(st.Snap(), now.Add(time.Second))
	if row := pickedRow(t, m); !strings.Contains(row, "Next C") {
		t.Errorf("one song on, the pick is %q, want Next C", row)
	}
	st.ApplyTrackField(protocol.FieldTitle, "Next C")
	tick(m, now.Add(2*time.Second)) // its cover is asked for here
	render(t, m)
	playing := st.Snap().Playing
	m.key(ke(kEnter))
	if st.Snap().Playing != playing || f.skips != 0 || len(m.pending) != 0 || m.now.pickURI != "" {
		t.Errorf("enter as the picked song began: playing %v -> %v, %d skips", playing, st.Snap().Playing, f.skips)
	}
}

// A list longer than its room scrolls: the picked row is always on screen.
func TestPickedRowIsAlwaysDrawn(t *testing.T) {
	for _, sz := range [][2]int{{24, 80}, {30, 110}, {22, 58}} {
		m, _, _, _ := pickModel(t, 14)
		m.rows, m.cols = sz[0], sz[1]
		render(t, m)
		if m.nextShown == 0 || m.nextShown >= 14 {
			t.Fatalf("%v: %d rows shown, want some and not all", sz, m.nextShown)
		}
		for i := range 14 {
			m.key(ke(kDown))
			want := "Next " + string(rune('B'+i))
			if row := pickedRow(t, m); !strings.Contains(row, want) {
				t.Fatalf("%v: press %d: picked row %q, want %q", sz, i+1, row, want)
			}
		}
	}
}

// With no list to pick from the arrows say why, name the volume keys and
// leave the volume alone.
func TestArrowsWithNoListSayWhy(t *testing.T) {
	m, st, sent := makeModel(t) // no Spotify login
	m.rows, m.cols = 30, 100
	render(t, m)
	vol := st.Snap().Vol
	m.key(ke(kDown))
	if !strings.Contains(m.notice, "press l") || !strings.Contains(m.notice, "+ − volume") {
		t.Errorf("notice = %q", m.notice)
	}
	if got := sent(); len(got) != 0 || st.Snap().Vol != vol {
		t.Errorf("the arrow sent %v, volume %d -> %d", got, vol, st.Snap().Vol)
	}
	// a list with no room on screen cannot be picked from
	m, st, f, _ := pickModel(t, 4)
	m.rows, m.cols = MiniRows, MiniCols
	render(t, m)
	m.key(ke(kDown))
	playing := st.Snap().Playing
	m.key(ke(kEnter))
	if m.now.pickURI != "" || f.skips != 0 || st.Snap().Playing == playing {
		t.Errorf("no list on screen: picked %q, %d skips, enter toggled %v", m.now.pickURI, f.skips, st.Snap().Playing != playing)
	}
}

// The terminal is told to keep the wheel off the arrow keys only when it says
// that it does that, and the run remembers to undo it.
func TestWheelIsNoArrowKey(t *testing.T) {
	for _, tc := range []struct {
		mode  ansi.Mode
		value ansi.ModeSetting
		off   bool
	}{
		{altScroll, ansi.ModeSet, true},
		{altScroll, ansi.ModeReset, false},
		{altScroll, ansi.ModeNotRecognized, false},
		{ansi.ModeFocusEvent, ansi.ModeSet, false},
	} {
		m, _, _ := makeModel(t)
		_, cmd := m.Update(tea.ModeReportMsg{Mode: tc.mode, Value: tc.value})
		var out bytes.Buffer
		if cmd != nil {
			if raw, ok := cmd().(tea.RawMsg); ok {
				fmt.Fprint(&out, raw.Msg)
			}
		}
		if m.wheelOff != tc.off || strings.Contains(out.String(), "\x1b[?1007l") != tc.off {
			t.Errorf("mode %v is %v: wheelOff %v, sent %q", tc.mode, tc.value, m.wheelOff, out.String())
		}
	}
}
