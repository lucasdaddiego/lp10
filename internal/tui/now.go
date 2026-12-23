// What is playing. The tunnel says whether the LP10 plays and names a track
// when it changes; Spotify, once logged in, knows the rest: the cover, the
// position, the song that was already on when lp10 started, and what comes
// next. Spotify is asked when the tunnel reports a change and now and then
// between, and its answer counts only when it is about this very LP10.

package tui

import (
	"context"
	"errors"
	"image"
	"image/color"
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lucasdaddiego/lp10/internal/artwork"
	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
)

const (
	clockAfter  = 30 * time.Minute // a pause this long gives the screen to the clock
	pollSettle  = 800 * time.Millisecond
	pollPlaying = 10 * time.Second
	pollPaused  = time.Minute
	pollRetry   = 30 * time.Second
	pollLagging = 3 // extra looks while Spotify still names the last song
	// jumpTimeout is the limit of a jump: Spotify lists 20 songs at the most,
	// and a skip takes about a second of it (timed live 2026-12-23).
	jumpTimeout = time.Minute
	seekStep    = 10 * time.Second
	seekSettle  = 400 * time.Millisecond // presses this close together are one seek
	// nextFor is how long the list of what comes next is believed. The phone
	// can queue a song or shuffle at any moment and nothing tells lp10, so the
	// list is read again when it is this old: one more request in every third
	// look while a song plays, not one with each.
	nextFor = 30 * time.Second
)

type nowState struct {
	pb      *spotify.Playback // what Spotify has loaded on this LP10, or nil
	at      time.Time         // when pb.Position held
	running bool              // the position moves
	next    []spotify.Track
	nextAt  time.Time // when next was read

	// polling: when the next look is due (zero: only a change asks for one),
	// the look that is out, and until when Spotify asked to be left alone
	due, waitUntil time.Time
	busy           bool
	seq            int
	lagging        int
	failed         bool // the last look failed, and the notice line has said so

	// what the last tick saw, to notice changes
	seen       bool
	title      string
	service    string
	device     string
	canRead    bool
	quietSince time.Time // when playback stopped, or was first seen stopped

	seekDue time.Time // a seek waits for the presses to end (zero: none)

	// the song picked in next ("": none) and the row it was last seen in: the
	// list moves up under the pick as songs play
	pickURI string
	pickAt  int

	coverURL   string // the cover asked for
	coverRetry bool   // the network kept it away: the next look asks again
	cover      image.Image
	colour     color.RGBA
	coloured   bool
}

type (
	nowMsg struct {
		seq  int
		pb   *spotify.Playback
		next []spotify.Track
		err  error
	}
	coverMsg struct {
		url      string
		img      image.Image
		colour   color.RGBA
		coloured bool
		retry    bool // no image, and not for good: the network failed
	}
	seekDoneMsg struct{ err error }
	jumpDoneMsg struct {
		track spotify.Track
		err   error
	}
)

// getCover fetches a cover; a var so tests reach no network.
var getCover = artwork.Get

// spotifySource reports whether the LP10 may be playing Spotify: it says so,
// or it is on the network and has not named a service.
func spotifySource(s protocol.Snapshot) bool {
	name := SourceName(s)
	return name == "Spotify" || name == "Network" || name == ""
}

// pollSoon asks for a look once a change has reached Spotify. A look that is
// already out was taken before the change: its answer would put the old
// state back on screen and move the next look a whole interval away.
func (m *model) pollSoon(now time.Time) {
	m.now.due, m.now.lagging = now.Add(pollSettle), 0
	m.now.dropLook()
}

// dropLook disowns the look that is out, if any: nowAnswer takes only the
// answer that carries the current number.
func (n *nowState) dropLook() {
	n.seq++
	n.busy = false
}

// position is how far into the song playback is at now.
func (n *nowState) position(now time.Time) time.Duration {
	if n.pb == nil {
		return 0
	}
	pos := n.pb.Position
	if n.running {
		pos += now.Sub(n.at)
	}
	if n.pb.Track.Duration > 0 {
		pos = min(pos, n.pb.Track.Duration)
	}
	return max(pos, 0)
}

// moveTo sets the position on screen, moving or not from there.
func (n *nowState) moveTo(pos time.Duration, now time.Time, running bool) {
	if n.pb != nil {
		pb := *n.pb
		pb.Position = pos
		n.pb = &pb
	}
	n.at, n.running = now, running
}

// nowTick runs on every logic tick: it follows the tunnel, and sends the look
// or the seek that is due.
func (m *model) nowTick(s protocol.Snapshot, now time.Time) {
	n := &m.now
	switch {
	case s.Playing:
		n.quietSince = time.Time{}
	case n.quietSince.IsZero():
		n.quietSince = now
	}
	if !s.Connected {
		n.seen = false
		n.moveTo(n.position(now), now, false)
		return
	}
	if !spotifySource(s) {
		n.pb, n.next, n.due, n.seekDue, n.service, n.pickURI = nil, nil, time.Time{}, time.Time{}, s.Service, ""
		n.dropLook()
		return
	}

	title, device, canRead := "", m.st.SpotifyDevice(), m.sp.CanRead()
	if s.Track != nil {
		title = s.Track.TrackName
	}
	if title != n.title && title != "" && (n.pb == nil || n.pb.Track.Name != title) {
		// a new song: one Spotify had lined up (not always the first of them:
		// a skip can pass several), or unknown until it answers
		if i := slices.IndexFunc(n.next, func(t spotify.Track) bool { return t.Name == title }); n.pb != nil && i >= 0 {
			n.pb = &spotify.Playback{DeviceID: n.pb.DeviceID, Playing: true, Track: n.next[i]}
			n.next = n.next[i+1:]
			n.at = now
		} else {
			n.pb, n.next = nil, nil
		}
		n.seekDue = time.Time{}
	}
	if s.Playing != n.running {
		n.moveTo(n.position(now), now, s.Playing)
		m.pollSoon(now)
	}
	if !n.seen || title != n.title || s.Service != n.service || device != n.device || canRead != n.canRead {
		m.pollSoon(now)
	}
	n.seen, n.title, n.service, n.device, n.canRead = true, title, s.Service, device, canRead
	if !canRead {
		n.pb, n.next = nil, nil
	}
	m.wantCover()
	if !canRead || device == "" {
		return
	}

	if !n.seekDue.IsZero() {
		if now.Before(n.seekDue) {
			return
		}
		n.seekDue = time.Time{}
		pos, sp := n.position(now), m.sp
		n.dropLook()        // an answer from before the seek has the old position
		n.due = time.Time{} // and so has one from before Spotify took it: seekDoneMsg asks
		m.request(func(ctx context.Context) tea.Msg { return seekDoneMsg{sp.Seek(ctx, device, pos)} })
		return
	}
	if ended := n.running && n.pb != nil && n.pb.Track.Duration > 0 && n.position(now) >= n.pb.Track.Duration; ended && n.due.After(now.Add(pollSettle*2)) {
		m.pollSoon(now)
	}
	if n.busy || n.due.IsZero() || now.Before(n.due) || now.Before(n.waitUntil) {
		return
	}
	n.busy = true
	n.seq++
	n.due = time.Time{}
	seq, sp, known := n.seq, m.sp, ""
	if n.pb != nil && len(n.next) > 0 && now.Sub(n.nextAt) < nextFor {
		known = n.pb.Track.URI // the same song and a fresh list: the look leaves the list alone
	}
	m.request(func(ctx context.Context) tea.Msg {
		msg := nowMsg{seq: seq}
		if msg.pb, msg.err = sp.Player(ctx); msg.err == nil && msg.pb != nil && msg.pb.DeviceID == device && msg.pb.Track.URI != known {
			msg.next, _ = sp.UpNext(ctx) // the list is an extra: without it the song still shows
		}
		return msg
	})
}

// request runs one Spotify request off the update loop.
func (m *model) request(f func(context.Context) tea.Msg) { m.requestFor(searchTimeout, f) }

// requestFor is request with a limit of its own.
func (m *model) requestFor(limit time.Duration, f func(context.Context) tea.Msg) {
	m.pending = append(m.pending, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		return f(ctx)
	})
}

// lookAgain sets when the next look is due: soon while the song plays, now
// and then while it is paused, and not at all once the clock has the screen
// (the next change on the tunnel asks again).
func (n *nowState) lookAgain(now time.Time) {
	n.due = now.Add(pollPlaying)
	if !n.running {
		n.due = now.Add(pollPaused)
		if now.Sub(n.quietSince) > clockAfter {
			n.due = time.Time{}
		}
	}
}

// nowAnswer takes Spotify's answer.
func (m *model) nowAnswer(msg nowMsg, now time.Time) {
	n := &m.now
	if msg.seq != n.seq {
		return
	}
	n.busy = false
	if msg.err != nil {
		if wait, ok := errors.AsType[*spotify.WaitError](msg.err); ok {
			n.waitUntil = now.Add(wait.After) // being told to wait is no fault
		} else if !n.failed {
			// Said once for a run of failures, not with every retry: the cover
			// and the position going stale need a reason on screen.
			n.failed = true
			m.failNotice(requestError(msg.err), "")
		}
		n.due = now.Add(pollRetry)
		return
	}
	n.failed = false
	if msg.pb == nil || msg.pb.DeviceID != n.device {
		// nothing loaded, or it plays somewhere else. While the box is paused
		// too, Spotify is left alone: the next change on the tunnel asks
		// again.
		n.pb, n.next = nil, nil
		if n.running {
			n.due = now.Add(pollPlaying)
		}
		return
	}
	if n.title != "" && msg.pb.Track.Name != n.title && n.lagging < pollLagging {
		n.lagging++ // the LP10 has moved on and Spotify has not heard yet
		n.due = now.Add(2 * pollSettle)
		return
	}
	switch same := n.pb != nil && n.pb.Track.URI == msg.pb.Track.URI; {
	case msg.next != nil:
		n.next, n.nextAt = upNext(msg.pb.Track, msg.next), now
	case !same:
		n.next = nil
	}
	n.pb, n.at = msg.pb, now
	n.lookAgain(now)
	if n.coverRetry {
		n.coverURL, n.coverRetry = "", false // Spotify answered, so the network is back
	}
	m.wantCover()
}

// picked is the row of the picked song in what is up next, or -1.
func (n *nowState) picked() int {
	if n.pickURI == "" {
		return -1
	}
	i := spotify.Nearest(n.next, n.pickURI, n.pickAt)
	if i >= 0 {
		n.pickAt = i
	}
	return i
}

// movePick is ↑↓ on the player: they pick a song from what is up next. The
// first press takes the first song, and ↑ from there lets go. With no list to
// pick from the notice says why, and names the volume keys: the arrows were
// those once.
func (m *model) movePick(delta int) {
	n, s := &m.now, m.st.Snap()
	switch {
	case !s.Connected:
		m.notifyWarn("not connected to the LP10 yet", noticeFor)
		return
	case !spotifySource(s):
		m.notify("only Spotify says what is up next · + − volume", noticeFor)
		return
	case !m.sp.CanRead():
		m.notify("press l to log in to Spotify and see what is up next · + − volume", noticeFor)
		return
	case n.pb == nil || len(n.next) == 0:
		m.notify("nothing up next · + − volume", noticeFor)
		return
	case m.nextShown == 0:
		m.notify("no room for what is up next · make the window taller", noticeFor)
		return
	}
	i := n.picked()
	if i < 0 {
		i = 0
	} else if i += delta; i < 0 {
		n.pickURI = ""
		return
	}
	n.pickAt = min(i, len(n.next)-1)
	n.pickURI = n.next[n.pickAt].URI
}

// jump skips forward to the picked song.
func (m *model) jump() {
	n := &m.now
	i := n.picked()
	if i < 0 { // it began, or the queue changed, just before the key
		n.pickURI = ""
		m.notifyWarn(spotify.ErrNotNext.Error(), noticeFor)
		return
	}
	if m.spotifyHeld() {
		return
	}
	device := m.sendTo()
	if device == "" {
		return
	}
	track, sp := n.next[i], m.sp
	n.pickURI = ""
	if i > 0 { // the very next song passes no other
		m.startHush(track.Name)
	}
	m.notify("skipping to "+track.Name+"…", jumpTimeout)
	m.requestFor(jumpTimeout, func(ctx context.Context) tea.Msg {
		return jumpDoneMsg{track: track, err: sp.SkipTo(ctx, device, track.URI, i)}
	})
}

// jumpAnswer takes the end of a jump, or what stopped it on the way.
func (m *model) jumpAnswer(msg jumpDoneMsg) {
	m.search.sending = false
	m.hush.over = true
	m.failNotice(m.asked(msg.err), "skipped to "+msg.track.Name)
	m.now.nextAt = time.Time{} // the next look reads the list again
	m.pollSoon(time.Now())
}

// upNext drops what Spotify pads a short queue with: the song that is
// playing, over and over.
func upNext(current spotify.Track, list []spotify.Track) []spotify.Track {
	out := make([]spotify.Track, 0, len(list))
	last := current.URI
	for _, t := range list {
		if t.URI == last {
			break
		}
		out = append(out, t)
		last = t.URI
	}
	return slices.Clip(out)
}

// wantCover fetches the cover of the song on screen when it is not the one in
// hand. One the server refuses, or that is no image lp10 can draw
// (artwork.ErrNoCover), is not asked for again: the pattern stands in for it.
// One the network kept away is asked for again after the next look Spotify
// answers, never sooner: a tick-by-tick retry would hammer a dead link.
func (m *model) wantCover() {
	n := &m.now
	if n.pb == nil || n.pb.Track.Cover == n.coverURL {
		return
	}
	n.coverURL, n.coverRetry, n.cover, n.coloured, m.tint = n.pb.Track.Cover, false, nil, false, nil
	if n.coverURL == "" {
		return
	}
	url, get := n.coverURL, getCover
	m.request(func(ctx context.Context) tea.Msg {
		msg := coverMsg{url: url}
		img, err := get(ctx, url)
		if err != nil {
			msg.retry = !errors.Is(err, artwork.ErrNoCover)
			return msg
		}
		msg.img = img
		msg.colour, msg.coloured = artwork.Dominant(img)
		return msg
	})
}

func (m *model) coverAnswer(msg coverMsg) {
	if n := &m.now; msg.url == n.coverURL {
		n.cover, n.colour, n.coloured, m.tint = msg.img, msg.colour, msg.coloured, nil
		n.coverRetry = msg.retry
	}
}

// seek moves within the song by delta: on screen at once, on the LP10 when
// the presses stop.
func (m *model) seek(delta time.Duration) {
	n, now := &m.now, time.Now()
	s := m.st.Snap()
	switch {
	case !s.Connected:
		m.notifyWarn("not connected to the LP10 yet", noticeFor)
	case !spotifySource(s):
		m.notify("only Spotify songs can be moved through", noticeFor)
	case !m.sp.CanRead():
		m.notify("press l to log in to Spotify first", noticeFor)
	case n.pb == nil:
		m.notify("Spotify has not named this song yet", noticeFor)
	case m.spotifyHeld():
	default:
		pos := max(n.position(now)+delta, 0)
		if d := n.pb.Track.Duration; d > 0 {
			pos = min(pos, max(d-time.Second, 0))
		}
		n.moveTo(pos, now, n.running)
		n.seekDue = now.Add(seekSettle)
		// A look that is out has the place from before the press: landing
		// before the seek goes, it would be the place the seek is sent to.
		n.dropLook()
	}
}

// song is what the screen names: Spotify's word for it when there is one,
// else what the tunnel announced.
type song struct {
	title, artist, album string
	link                 string // the song's own page, "" for a search
	pos, dur             time.Duration
}

// playing is the song loaded on the LP10, or nil when nobody has named it.
func (m *model) playing(s protocol.Snapshot, now time.Time) *song {
	if pb := m.now.pb; pb != nil {
		t := pb.Track
		return &song{title: t.Name, artist: t.Artists, album: t.Album, link: t.Link(), pos: m.now.position(now), dur: t.Duration}
	}
	if t := s.Track; t != nil {
		return &song{title: t.TrackName, artist: t.Artist, album: t.Album}
	}
	return nil
}

// label is the song on one line: title and artist, whichever are known.
func (g *song) label() string {
	if g == nil {
		return ""
	}
	return trackTitle(&protocol.Track{TrackName: g.title, Artist: g.artist, Album: g.album})
}

// idle reports whether the clock has the screen: connected with nothing
// loaded, or paused for so long that nobody is coming back to it.
func (m *model) idle(s protocol.Snapshot, now time.Time) bool {
	if !s.Connected || s.Playing {
		return false
	}
	if !s.Paused && m.now.pb == nil {
		return true
	}
	return !m.now.quietSince.IsZero() && now.Sub(m.now.quietSince) >= clockAfter
}
