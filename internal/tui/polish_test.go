// What the screens say at the sizes where they used to cut a sentence short,
// and the small rules of the keys and the read-outs around them.

package tui

import (
	"strings"
	"testing"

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
