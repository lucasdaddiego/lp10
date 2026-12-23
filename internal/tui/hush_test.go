package tui

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/tunnel"
)

// mutes are the mute writes queued for the device since the last call.
func mutes(m *model) (out []string) {
	for {
		select {
		case c := <-m.cmds:
			if c.Code == tunnel.MuteCode {
				out = append(out, fmt.Sprint(c.Val))
			}
		default:
			return out
		}
	}
}

func wantMutes(t *testing.T, m *model, when string, want ...string) {
	t.Helper()
	if got := mutes(m); !slices.Equal(got, want) {
		t.Errorf("%s: mute writes %v, want %v", when, got, want)
	}
}

// jumpTo picks the song down rows down and presses enter; the skips wait in
// m.pending.
func jumpTo(t *testing.T, m *model, down int) {
	t.Helper()
	render(t, m)
	for range down {
		m.key(ke(kDown))
	}
	m.key(ke(kEnter))
	if len(m.pending) == 0 {
		t.Fatalf("no jump: notice %q", m.notice)
	}
}

// The songs a jump passes are not heard, and the song it goes to is: the
// device is unmuted as soon as it names that one, before Spotify confirms.
func TestAJumpIsSilentUntilItsSong(t *testing.T) {
	m, st, _, now := pickModel(t, 4)
	mutes(m)
	jumpTo(t, m, 3)
	wantMutes(t, m, "on enter", "1")
	st.ApplyTrackField(protocol.FieldTitle, "Next B")
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "at a song on the way")
	st.ApplyTrackField(protocol.FieldTitle, "Next D")
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "at the song", "0")
	flush(m)
	m.hushTick(st.Snap(), now.Add(time.Second))
	wantMutes(t, m, "once Spotify confirms")
	if st.Snap().Muted {
		t.Error("the screen still says muted")
	}
	// a second jump right after is silent too
	jumpTo(t, m, 1+1)
	wantMutes(t, m, "on the second enter", "1")
}

// The jump's end unmutes also when the song never shows: a failed skip, or a
// title the tunnel spells another way.
func TestAFailedJumpUnmutes(t *testing.T) {
	m, st, f, now := pickModel(t, 4)
	mutes(m)
	jumpTo(t, m, 2)
	f.next = apiSong("X", "Another Playlist")
	flush(m)
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "a jump that failed", "1", "0")
}

// The unmute is sent again while the device still reports the mute, and once
// more on a new connection; after that a mute is somebody's own.
func TestTheUnmuteIsWatched(t *testing.T) {
	m, st, _, now := pickModel(t, 4)
	mutes(m)
	jumpTo(t, m, 2)
	flush(m)
	s := st.Snap()
	m.hushTick(s, now)
	wantMutes(t, m, "the end", "1", "0")
	s.Muted = true // the device's own word: the write was lost
	m.hushTick(s, now.Add(500*time.Millisecond))
	wantMutes(t, m, "too soon to say")
	m.hushTick(s, now.Add(3*time.Second))
	wantMutes(t, m, "still muted", "0")
	s.Muted, s.Connected = false, false
	m.hushTick(s, now.Add(4*time.Second))
	m.hushTick(s, now.Add(60*time.Second))
	wantMutes(t, m, "while the tunnel is down")
	s.Connected = true
	m.hushTick(s, now.Add(61*time.Second))
	wantMutes(t, m, "back", "0")
	m.hushTick(s, now.Add(61*time.Second+hushSure))
	s.Muted = true
	m.hushTick(s, now.Add(70*time.Second))
	wantMutes(t, m, "muted by somebody later")
}

// A mute that is the user's stays, and the mute key takes the jump's over.
func TestAJumpLeavesTheUsersMute(t *testing.T) {
	m, st, _, now := pickModel(t, 4)
	m.do("mute")
	mutes(m)
	jumpTo(t, m, 2)
	flush(m)
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "muted before the jump")
	if !st.Snap().Muted {
		t.Error("the jump unmuted the user's mute")
	}

	m, st, _, now = pickModel(t, 4)
	mutes(m)
	jumpTo(t, m, 2)
	m.do("mute")
	flush(m)
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "m during the jump", "1", "0")

	// the very next song passes no other: no mute at all
	m, st, _, now = pickModel(t, 4)
	mutes(m)
	jumpTo(t, m, 1)
	flush(m)
	m.hushTick(st.Snap(), now)
	wantMutes(t, m, "a jump of one")
}

// A quit in the middle of a jump does not leave the device muted.
func TestQuitDuringAJumpUnmutes(t *testing.T) {
	m, _, _, _ := pickModel(t, 4)
	mutes(m)
	m.quitHush()
	wantMutes(t, m, "a quit with no jump")
	jumpTo(t, m, 2)
	m.quitHush()
	wantMutes(t, m, "a quit during a jump", "1", "0")
}
