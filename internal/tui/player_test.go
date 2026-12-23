package tui

// The player's faces under the tunnel alone: a track, playing without a title
// yet, paused, idle, connecting.

import (
	"strings"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// Connecting: the search figure in the art slot, the connecting copy.
func TestPlayerConnecting(t *testing.T) {
	st := protocol.NewState()
	st.StartConnection()
	m, _, _ := modelWith(st)
	m.rows, m.cols = 40, 120
	out := clean(render(t, m))
	for _, want := range []string{"connecting to LP10…", "searching for LP10", "● connecting…"} {
		if !strings.Contains(out, want) {
			t.Errorf("connecting screen lacks %q:\n%s", want, out)
		}
	}
	if !m.searchLive || m.motifLive {
		t.Error("connecting should draw the search figure")
	}
}

// The mini line names each state in one row: the error while connected and
// fresh, the track (or the source while untitled) with the volume or "muted"
// and the sleep countdown, "nothing playing" when idle, "connecting" else.
func TestMiniLineStates(t *testing.T) {
	now := time.Now()
	track := &protocol.Track{TrackName: "Song", Artist: "Band"}
	cases := []struct {
		name string
		s    protocol.Snapshot
		want string
	}{
		{"connecting", protocol.Snapshot{}, GL["note"] + " connecting to LP10…"},
		{"connecting with an error", protocol.Snapshot{Error: "no such host", ErrorAt: now}, GL["note"] + " connecting to LP10…"},
		{"idle", protocol.Snapshot{Connected: true, Vol: 30}, GL["note"] + " nothing playing"},
		{"playing a track", protocol.Snapshot{Connected: true, Playing: true, Track: track, Vol: 30}, GL["play"] + " Song — Band  30%"},
		{"paused a track", protocol.Snapshot{Connected: true, Paused: true, Track: track, Vol: 30}, GL["pause"] + " Song — Band  30%"},
		{"playing untitled", protocol.Snapshot{Connected: true, Playing: true, Service: "spotify", Vol: 30}, GL["play"] + " Playing on Spotify  30%"},
		{"playing unnamed", protocol.Snapshot{Connected: true, Playing: true, Vol: 30}, GL["play"] + " Playing  30%"},
		{"muted", protocol.Snapshot{Connected: true, Playing: true, Track: track, Vol: 30, Muted: true}, GL["play"] + " Song — Band  muted"},
		{"a fresh error", protocol.Snapshot{Connected: true, Playing: true, Track: track, Error: "connection refused", ErrorAt: now},
			GL["warn"] + " the device refused the connection on :2018"},
		{"an aged error", protocol.Snapshot{Connected: true, Playing: true, Track: track, Vol: 30, Error: "x", ErrorAt: now.Add(-ErrorDisplayDuration)},
			GL["play"] + " Song — Band  30%"},
	}
	m, _, _ := makeModel(t)
	m.cols = 80
	for _, c := range cases {
		if got := stripANSI(m.renderMini(c.s, now)); got != c.want {
			t.Errorf("%s: mini = %q, want %q", c.name, got, c.want)
		}
		for _, cols := range []int{1, 10, 30} {
			m.cols = cols
			if got := visWidth(m.renderMini(c.s, now)); got >= max(cols, 2) {
				t.Errorf("%s at %d cols: mini is %d wide", c.name, cols, got)
			}
		}
		m.cols = 80
	}
	m.sleepAt = now.Add(20 * time.Minute)
	if got := stripANSI(m.renderMini(cases[3].s, now)); got != GL["play"]+" Song — Band  30%  "+GL["sleep"]+" 20m" {
		t.Errorf("mini with the timer = %q", got)
	}
}

// Through View at a mini size the frame is one bare line, and any open view
// falls back to the player.
func TestMiniFrameFallsBackToThePlayer(t *testing.T) {
	m, _, _ := makeModel(t)
	m.view = viewDiag
	m.rows, m.cols = MiniRows-1, MiniCols+20
	if out := clean(render(t, m)); out != GL["play"]+" De Música Ligera — Soda Stereo  44%" {
		t.Errorf("mini frame = %q", out)
	}
	if m.view != viewPlayer {
		t.Errorf("the mini frame left the view on %s", viewNames[m.view])
	}
	m.rows, m.cols = MiniRows+5, MiniCols-1
	render(t, m)
}

// The frame clock ticks fast only while something on screen moves: the motif
// while playing, the search figure while connecting. Paused, idle or with
// neither on screen it idles, and the logic tick never advances it.
func TestFrameTickFollowsWhatMoves(t *testing.T) {
	m, st, _ := makeModel(t)
	m.motifLive = true
	before := m.frame
	if _, cmd := m.Update(frameMsg{}); m.frame != before+1 || cmd == nil {
		t.Errorf("playing+motif: frame %d -> %d, want +1 and a reschedule", before, m.frame)
	}
	m.motifLive = false
	held := m.frame
	m.Update(frameMsg{})
	if m.frame != held {
		t.Errorf("motif not live: frame advanced to %d", m.frame)
	}
	m.motifLive = true
	st.ApplyPlaying(false)
	m.Update(frameMsg{})
	if m.frame != held {
		t.Errorf("paused: frame advanced to %d, want frozen at %d", m.frame, held)
	}
	// the search figure needs the link down
	m.searchLive = true
	m.Update(frameMsg{})
	if m.frame != held {
		t.Error("a connected search figure (a stale flag) should not tick")
	}
	st.Disconnect()
	m.Update(frameMsg{})
	if m.frame != held+1 {
		t.Errorf("connecting: frame %d, want %d", m.frame, held+1)
	}
	// the logic tick advances the marquee, never the frame
	scroll, frame := m.scroll, m.frame
	m.Update(logicMsg{})
	if m.scroll != scroll+1 || m.frame != frame {
		t.Errorf("logic tick: scroll %d->%d frame %d->%d", scroll, m.scroll, frame, m.frame)
	}
}

// The plasma is a pure function of (w, h, frame): a re-render of a still frame
// reuses the cached block, a new frame rebuilds it.
func TestMotifCache(t *testing.T) {
	m, _, _ := makeModel(t)
	a := m.motif(20, 8)
	if b := m.motif(20, 8); &a[0] != &b[0] {
		t.Error("an unchanged frame should come from the cache")
	}
	m.frame++
	if c := m.motif(20, 8); &a[0] == &c[0] {
		t.Error("a new frame should rebuild the motif")
	}
	if d := m.motif(21, 8); len(d) != 8 || visWidth(d[0]) != 21 {
		t.Errorf("a resized motif = %d rows of %d", len(d), visWidth(d[0]))
	}
}

// A track the tunnel announced, with the cover's place beside it and without.
func TestPlayerShowsTheTrack(t *testing.T) {
	m, _, _ := makeModel(t)
	for _, sz := range [][2]int{{40, 120}, {20, 64}} {
		m.rows, m.cols = sz[0], sz[1]
		out := clean(render(t, m))
		for _, want := range []string{"De Música Ligera", "Soda Stereo", "Canción Animal", GL["play"] + " Playing on Spotify", "vol ", "44%", loginHint[:20]} {
			if !strings.Contains(out, want) {
				t.Errorf("%v lacks %q:\n%s", sz, want, out)
			}
		}
		for _, absent := range []string{untitledHint, "nothing playing", "connecting", "Up next"} {
			if strings.Contains(out, absent) {
				t.Errorf("%v carries %q", sz, absent)
			}
		}
		if !m.motifLive {
			t.Errorf("%v: no pattern in the cover's place", sz)
		}
	}
	m.do("mute")
	if out := clean(render(t, m)); !strings.Contains(out, "muted") || strings.Contains(out, "44%") {
		t.Errorf("muted player:\n%s", out)
	}
}

// A run that started mid-song says so until the next title, and pausing it
// shows a pause, not the clock of an idle box.
func TestPlayerWithoutATitle(t *testing.T) {
	m, st, _ := modelWith(untitledState())
	m.rows, m.cols = 40, 120
	if out := clean(render(t, m)); !strings.Contains(out, "Playing on Spotify") || !strings.Contains(out, untitledHint) || !m.motifLive {
		t.Errorf("untitled player:\n%s", out)
	}
	m.do("toggle")
	for _, sz := range [][2]int{{40, 120}, {20, 64}} {
		m.rows, m.cols = sz[0], sz[1]
		out := clean(render(t, m))
		if !strings.Contains(out, GL["pause"]+" Paused on Spotify") || strings.Contains(out, "press space") || strings.Contains(out, "nothing playing") {
			t.Errorf("%v: paused without a title:\n%s", sz, out)
		}
	}
	st.ApplyTrackField(protocol.FieldTitle, "Big Bang")
	if out := clean(render(t, m)); !strings.Contains(out, "Big Bang") || strings.Contains(out, untitledHint) {
		t.Errorf("after TIT:\n%s", out)
	}
}

// The clock takes over from a pause after half an hour, still naming what is
// paused, and gives way as soon as it plays again.
func TestLongPauseShowsTheClock(t *testing.T) {
	m, st, _ := makeModel(t)
	m.rows, m.cols = 40, 120
	st.ApplyPlaying(false)
	start := time.Now()
	m.nowTick(st.Snap(), start)
	if m.idle(st.Snap(), start.Add(clockAfter-time.Second)) {
		t.Error("the song should stay for half an hour")
	}
	out := clean(strings.Join(m.windowRows(start.Add(clockAfter), 116), "\n"))
	if !strings.Contains(out, "█████") || !strings.Contains(out, "paused · De Música Ligera") || !strings.Contains(out, "press space") {
		t.Errorf("after half an hour:\n%s", out)
	}
	st.ApplyPlaying(true)
	m.nowTick(st.Snap(), start.Add(clockAfter))
	if m.idle(st.Snap(), start.Add(clockAfter)) || !m.now.quietSince.IsZero() {
		t.Error("playing again should bring the song back")
	}
}
