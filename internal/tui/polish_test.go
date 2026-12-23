// What the screens say at the sizes where they used to cut a sentence short,
// and the small rules of the keys and the read-outs around them.

package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
)

// A session lp10 joins midway has no service word from the tunnel, only the
// network input. Once Spotify names this box as the one that plays, the
// player says Spotify; with no word from Spotify it stays the device's.
func TestSourceIsSpotifyOnceSpotifyNamesTheBox(t *testing.T) {
	st := protocol.NewState()
	connect(st)
	st.ApplyStatus("NET", false, 44, true)
	m, _, _ := modelWith(st)
	m.rows, m.cols = 30, 90
	if out := clean(render(t, m)); !strings.Contains(out, "Playing on Network") {
		t.Fatalf("without Spotify's word the source is the device's:\n%s", out)
	}
	m.now.pb = &spotify.Playback{Playing: true, Track: spotify.Track{Name: "Song", Artists: "Band"}}
	if out := clean(render(t, m)); !strings.Contains(out, "Playing on Spotify") || strings.Contains(out, "Network") {
		t.Errorf("Spotify named the box, the source should say so:\n%s", out)
	}
	// a service the device did name is never overruled
	st.ApplyVendor("tidal")
	if out := clean(render(t, m)); !strings.Contains(out, "Playing on TIDAL") {
		t.Errorf("the device's own service word should stand:\n%s", out)
	}
}

// No sentence on the player or the help page ends in an ellipsis at the
// common sizes: the login hint fits the narrowest column a cover leaves, and
// the help meanings wrap. The connecting screen wraps too, so it says the
// whole of what it waits for.
func TestNothingIsCutShortAtCommonSizes(t *testing.T) {
	disc := protocol.NewState()
	disc.StartConnection()
	disc.StartConnection()
	disc.Note("cannot reach :2018: dial tcp 192.0.2.40:2018: connect: connection refused")
	disc.SetLSSDP(&protocol.LSSDPInfo{FW: "AR241CP_8747.29.2", State: "S", NetMode: "ETH0"})
	for _, sz := range [][2]int{{25, 70}, {30, 90}, {40, 120}} {
		for _, v := range []view{viewPlayer, viewHelp} {
			m, _, _ := modelWith(playingState())
			m.rows, m.cols, m.view = sz[0], sz[1], v
			for ln := range strings.SplitSeq(clean(render(t, m)), "\n") {
				if strings.HasSuffix(strings.TrimRight(ln, " "), GL["ell"]) {
					t.Errorf("%s at %dx%d cuts a line short: %q", viewNames[v], sz[0], sz[1], ln)
				}
			}
		}
		m, _, _ := modelWith(disc)
		m.rows, m.cols = sz[0], sz[1]
		out := clean(render(t, m))
		for _, want := range []string{"on", ":2018", "answering", "yet"} {
			if !strings.Contains(out, want) {
				t.Errorf("connecting at %dx%d lost %q:\n%s", sz[0], sz[1], want, out)
			}
		}
		if strings.Contains(out, "not"+GL["ell"]) || strings.Contains(out, "on "+GL["ell"]) {
			t.Errorf("connecting at %dx%d cuts a line short:\n%s", sz[0], sz[1], out)
		}
	}
}

// A slider whose value the device has not reported draws no knob: one at the
// left end would read as the minimum.
func TestUnreadSliderHasNoKnob(t *testing.T) {
	m, st, _ := modelWith(playingState())
	m.rows, m.cols, m.view = 30, 90, viewEQ
	row := frameRowWith(clean(render(t, m)), "Treble")
	if strings.Contains(row, "●") || !strings.Contains(row, "—") {
		t.Fatalf("unread Treble row = %q, want a bare track and a dash", row)
	}
	st.ApplyTunnel("TRE", 0)
	if row := frameRowWith(clean(render(t, m)), "Treble"); !strings.Contains(row, "●") {
		t.Errorf("read Treble row = %q, want its knob", row)
	}
}

// The note about the focused control shows only with a row to print in: a
// short frame keeps the sliders and drops the note's head with it.
func TestSoundNoteNeedsRoom(t *testing.T) {
	m, _, _ := modelWith(playingState())
	m.rows, m.cols, m.view = 20, 58, viewEQ
	if out := clean(render(t, m)); strings.Contains(out, "── EQ ") {
		t.Errorf("a frame with no row for the note should not print its head:\n%s", out)
	}
	m.rows = 30
	if out := clean(render(t, m)); !strings.Contains(out, "── EQ ") || !strings.Contains(out, "EQ on applies") {
		t.Errorf("a tall frame should print the note:\n%s", out)
	}
}

// The fixed hardware facts wrap under themselves; the live rows above them
// still clip, so a long title never moves a row.
func TestHardwareFactsWrap(t *testing.T) {
	m, _, _ := modelWith(playingState())
	m.rows, m.cols, m.view = 40, 70, viewDiag
	out := clean(render(t, m))
	if !strings.Contains(out, "declared,") || !hasRow(out, "absent)") || strings.Contains(frameRowWith(out, "line in"), GL["ell"]) {
		t.Errorf("the line-in fact should wrap, not clip:\n%s", out)
	}
}

// The system view names the host lp10 talks to now: the one a search during
// the run moved to, once there is one.
func TestSystemViewShowsThePresentHost(t *testing.T) {
	m, st, _ := modelWith(playingState())
	m.rows, m.cols, m.view = 40, 120, viewDiag
	if row := frameRowWith(clean(render(t, m)), "host "); !strings.Contains(row, testHost) {
		t.Fatalf("host row = %q, want the configured host", row)
	}
	st.SetHost("192.0.2.77")
	if row := frameRowWith(clean(render(t, m)), "host "); !strings.Contains(row, "192.0.2.77") || strings.Contains(row, testHost) {
		t.Errorf("host row = %q, want the host the search found", row)
	}
}

// The cover is a picture beside the song, not the page: a third of the width
// and coverMaxRows at the most, at every size that has one, and the song
// keeps its column.
func TestCoverLeavesThePageToTheSong(t *testing.T) {
	m, _, _ := makeModel(t)
	seen := false
	for W := 20; W <= 300; W += 7 {
		for h := 4; h <= 80; h += 3 {
			w, rows := m.coverSize(W, h)
			if w == 0 {
				continue
			}
			seen = true
			if w > W/3 || rows > coverMaxRows || rows > h || W-w-coverGap < columnMinW {
				t.Errorf("W=%d h=%d: cover %dx%d", W, h, w, rows)
			}
		}
	}
	if !seen {
		t.Fatal("no size had a cover")
	}
}

// A window wider than playerMaxW centres the song's page and keeps it that
// wide: a row of "Up next" is read across, and the position is not a line
// across the room. The footer keeps the window's width.
func TestWideWindowCentresThePlayer(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Mid Song"), true, 61000)
	f.next = apiSong("B", "Next Song")
	m.rows, m.cols = 50, 200
	look(m, time.Now())
	out := clean(render(t, m))
	lead := margin + (m.cols-2*margin-playerMaxW)/2
	for _, sub := range []string{"Next Song", "Up next"} {
		lead, wide := lead, playerMaxW
		if sub == "Next Song" { // the mark of a picked song has the first two columns
			lead, wide = lead+2, wide-2
		}
		row := ""
		for ln := range strings.SplitSeq(out, "\n") {
			if strings.Contains(ln, sub) {
				row = strings.TrimRight(ln, " ")
			}
		}
		text := strings.TrimLeft(row, " ")
		if got := len(row) - len(text); got != lead || DispW(text) != wide {
			t.Errorf("%q row: %d columns in, %d wide; want %d and %d\n%s", sub, got, DispW(text), lead, wide, out)
		}
	}
	if row := frameRowWith(out, "1:01"); DispW(row) > playerMaxW {
		t.Errorf("the position row is %d wide: %q", DispW(row), row)
	}
	if !strings.HasSuffix(strings.TrimRight(frameRowWith(out, "q quit"), " "), "q quit") || !strings.HasSuffix(strings.Split(out, "\n")[m.rows-1], "q quit"+spaces(margin)) {
		t.Errorf("the footer should stay at the window's right edge:\n%s", out)
	}
}

// With no cover the song's own column holds what is next, and a song there
// reads as in the wide list: with its album and length.
func TestNarrowUpNextKeepsTheLength(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Mid Song"), true, 61000)
	f.next = apiSong("B", "Next Song")
	m.rows, m.cols = 40, 58
	look(m, time.Now())
	if row := frameRowWith(clean(render(t, m)), "Next Song"); !strings.Contains(row, "Band B · Album B") || !strings.HasSuffix(row, "3:20") {
		t.Errorf("the next song's row at 58 columns = %q", row)
	}
	m.cols = MiniCols // the narrowest window with a page
	if row := frameRowWith(clean(render(t, m)), "Next Song"); !strings.Contains(row, "Band B") || !strings.HasSuffix(row, "3:20") {
		t.Errorf("the next song's row at %d columns = %q", MiniCols, row)
	}
}

// A command that did not get through is said on the view it was pressed on,
// not only on the player.
func TestAFailedCommandShowsOnEveryView(t *testing.T) {
	st := playingState()
	st.Note("command not delivered")
	m, _, _ := modelWith(st)
	m.rows, m.cols = 32, 100
	for _, v := range []view{viewPlayer, viewEQ, viewDiag, viewSearch, viewHelp} {
		m.view = v
		if out := clean(render(t, m)); strings.Count(out, "command not delivered") != 1 {
			t.Errorf("view %v: the failed command should show once:\n%s", v, out)
		}
	}
}

// The footer offers what the keys can do: no seek before Spotify names the
// song, and no playback key with no device to take it.
func TestPlayerFooterFollowsTheState(t *testing.T) {
	m, _, _ := makeModel(t)
	m.rows, m.cols = 32, 100
	if foot := frameRowWith(clean(render(t, m)), "q quit"); strings.Contains(foot, "seek") || !strings.Contains(foot, "space play/pause") {
		t.Errorf("no song from Spotify: footer = %q", foot)
	}
	m.now.pb = &spotify.Playback{Playing: true, Track: spotify.Track{Name: "Song", Duration: time.Minute}}
	if foot := frameRowWith(clean(render(t, m)), "q quit"); !strings.Contains(foot, "←→ seek") {
		t.Errorf("a song from Spotify: footer = %q", foot)
	}
	st := protocol.NewState()
	st.StartConnection()
	m, _, _ = modelWith(st)
	m.rows, m.cols = 32, 100
	if foot := frameRowWith(clean(render(t, m)), "q quit"); strings.Contains(foot, "space") || !strings.Contains(foot, "4 system") {
		t.Errorf("not connected: footer = %q", foot)
	}
}

// A short sound view shows some of the controls, and its footer says how
// many more there are in each direction.
func TestShortSoundViewSaysThereIsMore(t *testing.T) {
	m, _, _ := makeModel(t)
	m.rows, m.cols, m.view = 9, 58, viewEQ
	out := clean(render(t, m))
	if foot := frameRowWith(out, "select"); !strings.Contains(foot, "↓") || !strings.Contains(foot, "more") {
		t.Errorf("the footer of a cut list = %q\n%s", foot, out)
	}
	m.rows, m.cols = 40, 100
	if foot := frameRowWith(clean(render(t, m)), "select"); strings.Contains(foot, "more") {
		t.Errorf("the footer of a whole list = %q", foot)
	}
}

// The help page never ends on a head with no key under it, and a narrow one
// keeps a way out beside the count of rows off-screen.
func TestHelpPageEndsOnAKeyAndKeepsTheWayOut(t *testing.T) {
	m, _, _ := makeModel(t)
	m.view = viewHelp
	for rows := 12; rows <= 44; rows++ {
		for _, cols := range []int{60, 100} {
			m.rows, m.cols, m.diagScroll = rows, cols, 0
			lines := strings.Split(clean(render(t, m)), "\n")
			last := ""
			for _, ln := range lines[:len(lines)-2] { // the footer and the blank row over it
				if s := strings.TrimSpace(ln); s != "" && !strings.HasPrefix(s, GL["play"]) {
					last = s
				}
			}
			if strings.HasPrefix(last, "──") {
				t.Errorf("%dx%d: the page ends on a head: %q", rows, cols, last)
			}
			if foot := lines[len(lines)-1]; strings.Contains(foot, "more row") && !strings.Contains(foot, "esc") {
				t.Errorf("%dx%d: the footer has no way out: %q", rows, cols, foot)
			}
		}
	}
}

// The lines of the connecting screen wrap evenly: the port does not sit
// alone under the sentence about it. And the hint of an idle box fits.
func TestWrappedLinesAndHintsAreWhole(t *testing.T) {
	m, _, _ := makeModel(t)
	rows := balanced(m.sty.pens().dim, "the device refused the connection on :2018", 36)
	if len(rows) != 2 || len(strings.Fields(stripANSI(rows[1]))) < 2 {
		t.Errorf("balanced rows = %q", rows)
	}
	if rows := balanced(m.sty.pens().dim, "short", 36); len(rows) != 1 || stripANSI(rows[0]) != "short" {
		t.Errorf("a line that fits = %q", rows)
	}
	m, _, _ = modelWith(idleState())
	for _, cols := range []int{MiniCols, 58, 60, 80, 120} {
		m.rows, m.cols = 20, cols
		if out := clean(render(t, m)); !strings.Contains(out, "press / to find a song") || strings.Contains(frameRowWith(out, "press /"), "…") {
			t.Errorf("%d columns: the idle hint is cut:\n%s", cols, out)
		}
	}
}

// Spotify's 429 holds every request, not only the look at the playback: a
// search or a seek inside the wait is not sent, and says why.
func TestSpotifyWaitHoldsEveryRequest(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Mid Song"), true, 61000)
	look(m, time.Now())
	m.failNotice(m.asked(&spotify.WaitError{After: 7 * time.Second}), "")
	if !strings.Contains(m.notice, "wait") || time.Until(m.now.waitUntil) < 6*time.Second {
		t.Fatalf("a 429 should set the wait: notice %q, wait %v", m.notice, time.Until(m.now.waitUntil))
	}
	m.notice = ""
	m.search.query = "song"
	m.searchEnter()
	if len(m.pending) != 0 || m.search.busy || !strings.Contains(m.notice, "wait") {
		t.Errorf("a search inside the wait: %d requests, busy %v, notice %q", len(m.pending), m.search.busy, m.notice)
	}
	at := m.now.position(time.Now())
	m.notice = ""
	m.seek(seekStep)
	if got := m.now.position(time.Now()); got-at > time.Second || !m.now.seekDue.IsZero() || !strings.Contains(m.notice, "wait") {
		t.Errorf("a seek inside the wait: position %v -> %v, notice %q", at, got, m.notice)
	}
	m.now.waitUntil = time.Now().Add(-time.Second)
	m.searchEnter()
	if len(m.pending) != 1 || !m.search.busy {
		t.Errorf("a search after the wait: %d requests, busy %v", len(m.pending), m.search.busy)
	}
}
