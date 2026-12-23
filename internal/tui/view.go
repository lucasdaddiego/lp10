// What every screen shares: View's size dispatch, the window's rows, the
// header with its tabs, the now-playing bar and the footer. The player itself
// is in player.go.

package tui

import (
	"cmp"
	"fmt"
	"net/url"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// View satisfies bubbletea v2's Model: the frame content plus the per-view
// terminal state that v1 carried as program options (the alt screen) or
// commands (the window title). The mouse is deliberately not captured — lp10
// is keyboard-only, and the terminal keeps its native selection. The wheel
// does nothing (altScroll).
func (m *model) View() tea.View {
	v := tea.NewView(m.viewContent())
	v.AltScreen = true
	v.WindowTitle = m.curTitle
	return v
}

// trackTitle joins track name and artist with the em-dash separator, omitting
// whichever side is missing so partial metadata never renders a dangling
// " — ", and falls back to the album when the device named neither ("" only
// when it named none of the three).
func trackTitle(t *protocol.Track) string {
	switch {
	case t.TrackName == "" && t.Artist == "":
		return t.Album
	case t.TrackName == "":
		return t.Artist
	case t.Artist == "":
		return t.TrackName
	default:
		return t.TrackName + " — " + t.Artist
	}
}

// frameBody lays content and tail into exactly h lines so the bordered frame can
// span the full window height. The tail (footer / help / error) is always pinned
// to the bottom; the content is either top-aligned or vertically centred in the
// space above it (center). When content + tail overflow h, content is trimmed
// from the bottom so the tail stays visible (rather than letting Bubble Tea
// guillotine the top off-screen).
func frameBody(content, tail []string, h int, center bool) []string {
	if h <= 0 {
		return nil
	}
	if len(tail) >= h {
		return tail[len(tail)-h:]
	}
	room := h - len(tail)
	if len(content) > room {
		content = content[:room]
	}
	top := 0
	if center {
		top = (room - len(content)) / 2
	}
	out := make([]string, h) // zero value "" fills the gaps
	copy(out[top:], content)
	copy(out[room:], tail)
	return out
}

// Now-playing marquee tuning: a line wider than its column scrolls horizontally,
// looping with a gap and pausing briefly at the start so the head stays readable.
const (
	marqueeGap      = "      " // blank run between loop repetitions
	marqueeColTicks = 2        // ticks per one-column shift (~200ms at the 100ms tick)
	marqueePauseCol = 10       // columns of pause at the start of each loop
)

// marquee renders one now-playing line into width w: returned unchanged when it
// fits, otherwise a scrolling w-wide window that loops over time (driven by the
// model's tick counter, so all lines advance together).
func (m *model) marquee(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if DispW(s) <= w {
		return s
	}
	strip := s + marqueeGap
	stripW := DispW(strip)
	pos := (m.scroll / marqueeColTicks) % (stripW + marqueePauseCol)
	off := 0
	if pos > marqueePauseCol {
		off = pos - marqueePauseCol
	}
	return dispWindow(strip+strip, off, w)
}

// sourceStyle tints a source name in its brand colour (a small, tasteful accent
// in the otherwise teal/grey header), falling back to the theme accent.
func sourceStyle(t *theme, name string) lipgloss.Style {
	fg := func(hex string) lipgloss.Style { return lipgloss.NewStyle().Foreground(lipgloss.Color(hex)) }
	switch name {
	case "Spotify":
		return fg("#1db954")
	case "TIDAL":
		return fg("#4fd4d4")
	case "AirPlay":
		return fg("#cfd6df")
	case "Bluetooth":
		return fg("#4a90d9")
	default:
		return t.sAcc
	}
}

// osc8 wraps text in an OSC 8 hyperlink to url. Terminals that support
// hyperlinks (Ghostty, kitty, iTerm2, modern VTE) make the text clickable;
// others ignore the escape and show the text verbatim. The sequence is zero
// display-width to lipgloss/x-ansi, but NOT to DispW (which counts the URL
// bytes), so only ever apply it at the outermost layer, past all width math.
func osc8(url, text string) string {
	if url == "" {
		return text
	}
	return "\x1b]8;;" + url + "\x1b\\" + text + "\x1b]8;;\x1b\\"
}

// spotifySearch builds an open.spotify.com search URL for query, or "" when the
// query is empty. Robust across sources (works for AirPlay/Bluetooth tracks too,
// where there's no Spotify URI), at the cost of landing on a search rather than
// the exact track.
func spotifySearch(query string) string {
	query = strings.TrimSpace(query)
	if query == "" {
		return ""
	}
	return "https://open.spotify.com/search/" + url.PathEscape(query)
}

// margin is the blank columns down each side of the window.
const margin = 2

// viewContent renders the whole window as a styled string.
func (m *model) viewContent() string {
	m.ensureTheme()
	if m.rows == 0 || m.cols == 0 {
		return ""
	}
	m.motifLive, m.searchLive = false, false // set true below iff the plasma / search figure is actually drawn
	m.nextShown = 0
	now := time.Now()
	if m.miniMode() {
		m.view = viewPlayer
		return m.renderMini(m.st.Snap(), now)
	}
	W := m.cols - 2*margin
	return fillWindow(m.windowRows(now, W), W)
}

// windowRows is the window's content, row by row: the header and the notice
// line, the view on show, and under every view but the player the bar that
// says what is playing.
func (m *model) windowRows(now time.Time, W int) []string {
	s := m.st.Snap()
	m.barOn = m.rows >= barMinRows && m.view != viewPlayer && s.Connected && !m.idle(s, now)
	notice := m.noticeRow(now, W)
	// A command that did not get through is said on the page it was pressed
	// on. The player and the system view have their own row for it.
	if text := hiccup(s, now); text != "" && m.view != viewPlayer && m.view != viewDiag {
		notice = m.sty.pens().red.render(Clip(text, W))
	}
	out := []string{m.headerRow(s, now, W), notice}
	var body []string
	switch m.view {
	case viewEQ:
		body = m.renderEQ(W)
	case viewDiag:
		body = m.renderDiagnostic(m.st.DiagnosticView(), now, W)
	case viewSearch:
		body = m.renderSearch(W)
	case viewHelp:
		body = m.renderHelp(W)
	default:
		body = m.renderPlayer(s, now, W)
	}
	if !m.barOn || len(body) == 0 {
		return append(out, body...)
	}
	// each view ends in its footer, and the bar goes above that
	last := len(body) - 1
	return append(append(append(out, body[:last]...), m.nowBar(s, now, W), ""), body[last])
}

const (
	sharedRows = 2  // the header and the notice line
	barRows    = 2  // the now-playing bar and the blank row under it
	barMinRows = 18 // a shorter window gives those rows to the view
)

// bodyRows is the height a view renders into.
func (m *model) bodyRows() int {
	if m.barOn {
		return m.rows - sharedRows - barRows
	}
	return m.rows - sharedRows
}

// fillWindow pads every row to the window's width between its margins. A row
// that measures wider than W (a renderer that mis-sized something) is clipped:
// one over-wide row would wrap and push the whole window down.
func fillWindow(rows []string, W int) string {
	widths := make([]int, len(rows))
	size := len(rows)
	for i, ln := range rows {
		if ln != "" { // most blank rows are "": skip the ANSI parse
			widths[i] = visWidth(ln)
		}
		size += len(ln) + max(W-widths[i], 0) + 2*margin
	}
	// The exact byte size: art carries a colour escape per cell, so growing
	// by columns would copy the nearly finished window again and again.
	var b strings.Builder
	b.Grow(size)
	for i, ln := range rows {
		if i > 0 {
			b.WriteByte('\n')
		}
		if widths[i] > W {
			ln, widths[i] = clipStyled(ln, W), W
		}
		b.WriteString(spaces(margin))
		b.WriteString(ln)
		b.WriteString(spaces(W - widths[i] + margin))
	}
	return b.String()
}

// headerRow is the row every view shares: the device, its connection light
// and the clock on the left, the tabs on the right.
func (m *model) headerRow(s protocol.Snapshot, now time.Time, W int) string {
	ps := m.sty.pens()
	stat := "● " + now.Format("15:04")
	styled := ps.acc.render("●") + ps.dim.render(now.Format(" 15:04"))
	if !s.Connected {
		stat = "● connecting…"
		if s.Attempts > 1 {
			stat = fmt.Sprintf("● reconnecting (%d)…", s.Attempts)
		}
		styled = ps.warn.render(stat)
	}
	// The sleep countdown is time-shaped, so it rides beside the clock: dim
	// until its last minute, then amber.
	if lbl, final := m.sleepLabel(now); lbl != "" {
		pen := ps.dim
		if final {
			pen = ps.warn
		}
		stat += "  " + lbl
		styled += "  " + pen.render(lbl)
	}
	statW := DispW(stat)
	name := Clip(m.cfg.Name, max(min(W-statW-numeralTabsW-4, 24), 4))
	left, leftW := ps.bri.render(name)+"  "+styled, DispW(name)+2+statW
	tabs, tabsW := m.tabs(W - leftW - 2)
	return between(left, leftW, tabs, tabsW, W)
}

// tabs renders the numbered views, the one on show lit, into at most room
// columns: with their names when those fit, else bare numbers, else nothing.
// The help page has no tab, so none is lit while it shows.
func (m *model) tabs(room int) (string, int) {
	ps := m.sty.pens()
	for _, named := range []bool{true, false} {
		var b strings.Builder
		w := 0
		for v := range view(numberedViews) {
			num, name := string(rune('1'+v)), ""
			if named {
				name = " " + viewNames[v]
			}
			if v == m.view {
				b.WriteString(ps.segOn.render(" " + num + name + " "))
			} else {
				b.WriteString(" " + ps.dim.render(num+name) + " ")
			}
			w += DispW(num+name) + 2
		}
		if w <= room {
			return b.String(), w
		}
	}
	return "", 0
}

// numeralTabsW is the tabs at their narrowest.
const numeralTabsW = 3 * numberedViews

// accent is the pen of whatever belongs to the song: the album's colour while
// its cover is known, else the theme's accent.
func (m *model) accent() pen {
	if t := m.albumTint(); t != nil {
		return t.acc
	}
	return m.sty.pens().accB
}

func (m *model) albumTint() *tint {
	if m.now.pb == nil || !m.now.coloured || m.covers == coverNone {
		return nil
	}
	if m.tint == nil {
		m.tint = newTint(m.now.colour, m.themeDark)
	}
	return m.tint
}

// meter draws a level or a position in the song's colour.
func (m *model) meter(frac float64, cells int) string {
	if t := m.albumTint(); t != nil {
		return lineMeterCells(frac, cells, t.mFill, t.mHead, m.sty.pens().mTrack)
	}
	return m.sty.lineMeter(frac, cells)
}

// playMark is the glyph for the play state.
func playMark(s protocol.Snapshot) string {
	if s.Playing {
		return GL["play"]
	}
	return GL["pause"]
}

// volumeText is the level in words.
func volumeText(s protocol.Snapshot) string {
	if s.Muted {
		return "muted"
	}
	return fmt.Sprintf("%d%%", s.Vol)
}

// clockText is a position or a length: "3:07", "1:02:03".
func clockText(d time.Duration) string {
	secs := int(max(d, 0) / time.Second)
	if h := secs / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, secs/60%60, secs%60)
	}
	return fmt.Sprintf("%d:%02d", secs/60, secs%60)
}

// nowBar is the song in one row, under every view but the player.
func (m *model) nowBar(s protocol.Snapshot, now time.Time, W int) string {
	ps := m.sty.pens()
	g := m.playing(s, now)
	vol := "vol " + volumeText(s)
	volPen := ps.dim
	if s.Muted {
		volPen = ps.red
	}
	right, rightW := volPen.render(vol), DispW(vol)
	if g != nil && g.dur > 0 {
		at := clockText(g.pos) + " / " + clockText(g.dur)
		text, w := ps.dim.render(at), DispW(at)
		if W >= 90 {
			text, w = m.meter(float64(g.pos)/float64(g.dur), 20)+"  "+text, w+22
		}
		right, rightW = text+"   "+right, w+3+rightW
	}
	mark := playMark(s) + " "
	what := Clip(cmp.Or(g.label(), m.stateText(s)), max(W-rightW-DispW(mark)-2, 1))
	return between(m.accent().render(mark)+ps.txt.render(what), DispW(mark)+DispW(what), right, rightW, W)
}

// footer prints the widest of hints that fits, against the right edge.
func (m *model) footer(hints []string, W int) string {
	hint := hints[len(hints)-1]
	for _, h := range hints {
		if DispW(h) <= W {
			hint = h
			break
		}
	}
	hint = Clip(hint, W)
	return spaces(W-DispW(hint)) + m.sty.pens().dmr.render(hint)
}
