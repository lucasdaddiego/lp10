// The silence of a jump. Going to a song further down "Up next" passes the
// ones before it, and each would play for about a second: lp10 mutes the
// device meanwhile. A mute that outlives its jump is a player that is broken
// to whoever stands in front of it, so the way back is watched until the
// device reports it, over a dropped connection too, and a quit takes it back
// first (Run).

package tui

import (
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/tunnel"
	"github.com/lucasdaddiego/lp10/internal/workers"
)

// hushSure is how long after the unmute the device's own word counts: a poll
// has come back by then, and State has stopped holding echoes off.
const hushSure = protocol.MuteHoldDuration + workers.StatusEvery + 500*time.Millisecond

// hush is lp10's own mute, for the length of a jump.
type hush struct {
	on    bool      // lp10 muted the device, and has not seen it unmuted
	title string    // the song that ends it
	over  bool      // the jump is done
	sent  time.Time // the last unmute (zero: none on this connection)
}

// startHush mutes the device until title plays or the jump ends. A device
// that is muted already is left alone: that mute is somebody's own.
func (m *model) startHush(title string) {
	if s := m.st.Snap(); s.Muted && !m.hush.on || !s.VolLive || !s.Connected {
		return
	}
	m.hush = hush{on: true, title: title}
	m.st.SetMute(true)
	m.send(tunnel.MuteCode, 1)
}

// hushTick runs on every logic tick: it takes the mute back when the song is
// there, and again as long as the device still reports it.
func (m *model) hushTick(s protocol.Snapshot, now time.Time) {
	h := &m.hush
	if !h.on {
		return
	}
	if s.Track != nil && s.Track.TrackName == h.title {
		h.over = true
	}
	switch {
	case !h.over:
	case !s.Connected:
		h.sent = time.Time{} // whether the last one arrived is not known
	case h.sent.IsZero(), s.Muted && now.Sub(h.sent) >= time.Second:
		m.unmute(now)
	case now.Sub(h.sent) >= hushSure:
		h.on = false
	}
}

func (m *model) unmute(now time.Time) {
	m.hush.sent = now
	m.st.SetMute(false)
	m.send(tunnel.MuteCode, 0)
}

// quitHush takes the mute back when lp10 ends in the middle of a jump.
func (m *model) quitHush() {
	if m.hush.on {
		m.unmute(time.Now())
	}
}
