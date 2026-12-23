// The player (1): the cover at the top left, a third of the width at the
// most, with the song beside it: what it is, where it is in it, the volume.
// Under the two, what comes next, across the whole width. A window too small
// for the cover keeps the song alone, one smaller still a single line.

package tui

import (
	"cmp"
	"strings"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

const (
	// The cover is a picture beside the song, not the page: at most
	// coverMaxRows tall and a third of the width, so the song's column is the
	// wider one and the rows under both are left for what comes next.
	coverMaxRows = 16
	coverMinH    = 8
	columnMinW   = 38 // the columns the song keeps beside a cover
	coverGap     = 3
	upNextMax    = 10 // in the song's own column, when there is no cover
	// playerMaxW is the widest the song's page gets. A wider window centres
	// it: a row is read across, and past this a title, who it is by and the
	// length are too far apart to be one row, and the position is a line
	// across the room.
	playerMaxW = 100
)

// untitledHint stands in for a title the device has not given: the tunnel
// names a track only when it changes.
const untitledHint = "the title shows when the song changes"

// loginHint is where the cover, the position and the missing title come from.
// It fits the narrowest column a cover leaves (columnMinW): a hint cut short
// names neither the key nor the reason.
const loginHint = "l · log in to Spotify for the cover"

// sourceName is where the music comes from, in the device's words unless
// Spotify knows better: its Connect engine plays on the network input, and
// the tunnel names the service only when one starts, so a session lp10 joins
// midway reads "Network". Spotify naming this box as the one that plays
// (now.pb) settles it.
func (m *model) sourceName(s protocol.Snapshot) string {
	name := SourceName(s)
	if (name == "Network" || name == "") && m.now.pb != nil {
		return "Spotify"
	}
	return name
}

// stateText is the play state in words, with where it plays from.
func (m *model) stateText(s protocol.Snapshot) string {
	word := "Paused"
	if s.Playing {
		word = "Playing"
	}
	if src := m.sourceName(s); src != "" {
		word += " on " + src
	}
	return word
}

// hiccup is what went wrong a moment ago while the device is connected (a
// command that did not get through), or "". Not reaching the device at all is
// told by the header and the lines under "connecting…".
func hiccup(s protocol.Snapshot, now time.Time) string {
	if s.Error == "" || !s.Connected || now.Sub(s.ErrorAt) >= ErrorDisplayDuration {
		return ""
	}
	return GL["warn"] + " " + friendlyError(s.Error)
}

func (m *model) renderMini(s protocol.Snapshot, now time.Time) string {
	ps := m.sty.pens()
	room := m.cols - 1
	switch {
	case hiccup(s, now) != "":
		return ps.red.render(Clip(hiccup(s, now), room))
	case !s.Connected:
		return ps.dim.render(Clip(GL["note"]+" connecting to LP10…", room))
	case m.idle(s, now):
		return ps.dim.render(Clip(GL["note"]+" nothing playing", room))
	}
	line := playMark(s) + " " + cmp.Or(m.playing(s, now).label(), m.stateText(s)) + "  " + volumeText(s)
	if lbl, _ := m.sleepLabel(now); lbl != "" {
		line += "  " + lbl
	}
	return ps.txt.render(Clip(line, room))
}

// playerHints are the player's footer, widest first. The rarer keys take
// their turn there (playerHintsRare) for four seconds in every sixteen.
var playerHints = []string{
	"space play/pause · ↑↓ pick a song · ←→ seek · n p next/previous · + − volume · m mute · / search · ? help · q quit",
	"space play/pause · ↑↓ pick a song · ←→ seek · n p skip · + − volume · m mute · / search · ? help · q quit",
	"space play/pause · ↑↓ pick a song · ←→ seek · + − volume · / search · ? help · q quit",
	"space play · ↑↓ pick a song · ←→ seek · + − volume · ? help · q quit",
	"space play · ↑↓ pick · + − vol · ? help · q quit",
}

// playerHintsPicked are the footer while a song of "Up next" is picked.
var playerHintsPicked = []string{
	"enter skip to this song · ↑↓ pick another · esc let go · space play/pause · ? help",
	"enter skip to this song · ↑↓ pick another · esc let go",
}

// playerHintsNoList are playerHints with no "Up next" on screen to pick from.
var playerHintsNoList = []string{
	"space play/pause · ←→ seek · n p next/previous · + − volume · m mute · / search · ? help · q quit",
	"space play/pause · ←→ seek · + − volume · / search · ? help · q quit",
	"space play · ←→ seek · + − vol · ? help · q quit",
}

// playerHintsNoSeek are playerHints while Spotify has not named the song:
// there is no position to move through either, and ←→ would only say so.
var playerHintsNoSeek = []string{
	"space play/pause · n p next/previous · + − volume · m mute · / search · ? help · q quit",
	"space play/pause · + − volume · m mute · / search · ? help · q quit",
	"space play · + − vol · m mute · ? help · q quit",
}

// playerHintsAway are the footer with no device to send a key to: the system
// view says what answers and what does not.
var playerHintsAway = []string{
	"4 system: what answers and what does not · ? help · q quit",
	"4 system · ? help · q quit",
	"? help · q quit",
}

var playerHintsRare = []string{
	"n p next/previous · m mute · s sleep timer · S cancel it · tab next view · l Spotify login",
	"n p next/previous · m mute · s sleep timer · tab next view",
	"n p next/previous · m mute · s sleep timer",
}

// playerFooter picks the footer's hints for what the keys can do now. It
// follows the page's render, which says whether "Up next" is on it.
func (m *model) playerFooter(s protocol.Snapshot) []string {
	switch {
	case !s.Connected:
		return playerHintsAway
	case m.nextShown > 0 && m.now.picked() >= 0:
		return playerHintsPicked
	case m.scroll%160 >= 120: // ticks are 100 ms
		return playerHintsRare
	case m.now.pb == nil:
		return playerHintsNoSeek
	case m.nextShown == 0:
		return playerHintsNoList
	}
	return playerHints
}

// renderPlayer is the player's body. The footer and the clock of an idle box
// have the window's width; the song's page has playerMaxW at the most.
func (m *model) renderPlayer(s protocol.Snapshot, now time.Time, full int) []string {
	tail := []string{"", ""} // the footer comes last: it names the keys of what is drawn
	if text := hiccup(s, now); text != "" {
		tail[0] = m.sty.pens().red.render(Clip(text, full))
	}
	h := m.bodyRows() - len(tail)
	if m.idle(s, now) {
		tail[1] = m.footer(m.playerFooter(s), full)
		return frameBody(m.renderIdle(s, now, full, h), tail, m.bodyRows(), false)
	}
	W := min(full, playerMaxW)
	var rows []string
	if artW, artH := m.coverSize(W, h); artW == 0 {
		rows = m.playerColumn(s, now, W, h, true)
	} else {
		colW := W - artW - coverGap
		art := m.artColumn(s, artW, artH)
		col := frameBody(m.playerColumn(s, now, colW, artH, false), nil, artH, true)
		rows = make([]string, artH)
		for i := range rows {
			rows[i] = padVis(art[i], artW) + spaces(coverGap) + col[i]
		}
		if s.Connected {
			rows = append(rows, m.upNextWide(W, h-artH)...)
		}
	}
	if lead := spaces((full - W) / 2); lead != "" {
		for i, row := range rows {
			if row != "" {
				rows[i] = lead + row
			}
		}
	}
	tail[1] = m.footer(m.playerFooter(s), full)
	return frameBody(rows, tail, m.bodyRows(), true)
}

// coverSize is the cover's box, square on the glass: coverMaxRows tall and a
// third of the width at the most, and never so wide that the song loses its
// column; zero when the window has no room for one worth looking at.
func (m *model) coverSize(W, h int) (w, rows int) {
	aspect := m.cellAspect()
	rows = min(h, coverMaxRows)
	w = int(float64(rows)*aspect + 0.5)
	if most := min(W/3, W-columnMinW-coverGap); w > most {
		w = most
		rows = min(int(float64(w)/aspect+0.5), h)
	}
	if rows < coverMinH || w < coverMinH {
		return 0, 0
	}
	return w, rows
}

// upNextWide is what comes next, under the cover and the song and as wide as
// both: a rule with its name, then a row a song — the title, who it is by
// and where it is from, and its length — for as many as room holds.
func (m *model) upNextWide(W, room int) []string {
	rows := m.nextRows(W, room-2) // a blank row and the head come first
	if len(rows) == 0 {
		return nil
	}
	return append([]string{"", m.sectionHead("Up next", W)}, rows...)
}

// nextRows are the songs of "Up next" that fit into room rows, the picked one
// marked and always among them. A song reads as it does in the search results.
func (m *model) nextRows(W, room int) []string {
	n := &m.now
	shown := min(room, len(n.next))
	if shown <= 0 || n.pb == nil {
		return nil
	}
	m.nextShown = shown
	pick := n.picked()
	first := max(min(pick-shown/2, len(n.next)-shown), 0)
	out := make([]string, 0, shown)
	for i, t := range n.next[first : first+shown] {
		out = append(out, m.trackRow(t, first+i == pick, true, W))
	}
	return out
}

// playerColumn is everything about the song, w wide and at most h tall. The
// blank rows go first when it does not fit. With next set, what is next gets
// the room left in the column: the layout without a cover, which has no rows
// under it to give.
func (m *model) playerColumn(s protocol.Snapshot, now time.Time, w, h int, next bool) []string {
	if !s.Connected {
		return m.connectingLines(s, w)
	}
	g := m.playing(s, now)
	blocks := [][]string{m.songLines(g, w), {m.stateRow(s, w)}, {m.volumeRow(s, w)}}
	if g != nil && g.dur > 0 {
		blocks[1] = append(blocks[1], m.seekRow(g, w))
	}
	var out []string
	for _, sep := range [][]string{{""}, nil} {
		out = nil
		for i, b := range blocks {
			if i > 0 {
				out = append(out, sep...)
			}
			out = append(out, b...)
		}
		if len(out) <= h {
			break
		}
	}
	if spotifySource(s) && !m.sp.CanRead() && h-len(out) >= 2 {
		out = append(out, "", m.sty.pens().dmr.render(Clip(loginHint, w)))
	}
	if next {
		if rows := m.nextRows(w, min(h-len(out)-3, upNextMax)); len(rows) > 0 {
			out = append(append(out, "", "", m.sty.pens().dim.render("Up next")), rows...)
		}
	}
	return out
}

// songLines are the title, the artist and the album; long ones scroll. They
// are links where the terminal supports it. The link wraps the finished line,
// so no width math ever sees its bytes.
func (m *model) songLines(g *song, w int) []string {
	ps := m.sty.pens()
	var out []string
	if g == nil {
		out = append(out, ps.bri.render(Clip("Unknown song", w)), ps.dim.render(Clip(untitledHint, w)))
	} else {
		title := cmp.Or(g.title, "—")
		out = append(out, osc8(cmp.Or(g.link, spotifySearch(strings.TrimSpace(title+" "+g.artist))), ps.bri.render(m.marquee(title, w))))
		if g.artist != "" {
			out = append(out, osc8(spotifySearch(g.artist), ps.txt.render(m.marquee(g.artist, w))))
		}
		if g.album != "" {
			out = append(out, osc8(spotifySearch(g.album), ps.dim.render(m.marquee(g.album, w))))
		}
	}
	return out
}

// connectingLines say what lp10 is waiting for. The LSSDP probe needs no
// tunnel, so it can tell a box that is up from one that is not there. The
// lines wrap: beside the figure the column is narrow, and the half that a
// clip would cut is the half that says what is wrong. The rows are evened
// out, so the port does not sit alone under the sentence about it.
func (m *model) connectingLines(s protocol.Snapshot, w int) []string {
	ps := m.sty.pens()
	out := []string{ps.bri.render(Clip("connecting to LP10…", w))}
	if s.Error != "" {
		out = append(out, balanced(ps.dim, friendlyError(s.Error), w)...)
	}
	switch {
	case s.LSSDPAlive && time.Since(s.LSSDPAt) < lssdpFresh:
		out = append(out, balanced(ps.dmr, "device is up on the LAN · :2018 not answering yet", w)...)
	case !s.LSSDPProbeAt.IsZero():
		out = append(out, wrapped(ps.dmr, "device not answering on the LAN", w)...)
	}
	return out
}

// stateRow is the play state and the source: the song's colour while it
// plays, amber while it is paused, the service in its own.
func (m *model) stateRow(s protocol.Snapshot, w int) string {
	ps := m.sty.pens()
	word, pen := "Paused", ps.warnB
	if s.Playing {
		word, pen = "Playing", m.accent()
	}
	row := pen.render(playMark(s) + " " + word)
	if src := m.sourceName(s); src != "" {
		row += ps.dim.render(" on ") + ps.brandPen(src).render(src)
	}
	return clipStyled(row, w)
}

// seekRow is the position: "1:20 ━━━●──── 3:40".
func (m *model) seekRow(g *song, w int) string {
	ps := m.sty.pens()
	at, end := clockText(g.pos), clockText(g.dur)
	at = spaces(DispW(end)-DispW(at)) + at // the bar must not shift at 10:00
	cells := max(w-DispW(at)-DispW(end)-2, 1)
	return clipStyled(ps.txt.render(at)+" "+m.meter(float64(g.pos)/float64(g.dur), cells)+" "+ps.dim.render(end), w)
}

// volumeRow is the level, or a red "muted" with the level it returns to.
func (m *model) volumeRow(s protocol.Snapshot, w int) string {
	ps := m.sty.pens()
	cells := min(max(w-10, 1), 24)
	bar := m.meter(float64(s.Vol)/100, cells)
	if s.Muted {
		bar = ps.dmr.render(dashes(cells))
		return clipStyled(ps.dim.render("vol")+" "+bar+" "+ps.red.render("muted"), w)
	}
	return clipStyled(ps.dim.render("vol")+" "+bar+" "+ps.txt.render(volumeText(s)), w)
}
