// The search view (2 or /): find a song on Spotify and play it on the LP10
// this lp10 is connected to. It is one of three pages, by what is still
// missing: the client ID, the login, or neither, which is the search itself.
// Requests run as Bubble Tea commands and come back as messages, so typing
// and the rest of the screen never wait for the network.

package tui

import (
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
)

const (
	maxQuery      = 200 // runes
	searchTimeout = 25 * time.Second
	noticeForFail = 6 * time.Second // a failure is worth reading
	dashboardURL  = "https://developer.spotify.com/dashboard"
)

type searchState struct {
	id    string // the client ID being typed
	query string

	results []spotify.Track
	found   string // the query results answer ("" before the first search)
	sel     int
	seq     int  // numbers the searches: an older answer must not replace a newer one
	busy    bool // a search is out
	sending bool // a play request is out

	login  *spotify.Login // the attempt in progress
	cancel context.CancelFunc
}

type (
	searchDoneMsg struct {
		seq    int
		query  string
		tracks []spotify.Track
		err    error
	}
	playDoneMsg struct {
		track spotify.Track
		err   error
	}
	queueDoneMsg struct {
		track spotify.Track
		err   error
	}
	loginDoneMsg struct {
		login *spotify.Login
		err   error
	}
)

// openBrowser opens url on this machine, best effort: over ssh, or with no
// browser here, the page's own link and the paste do the job. A var so tests
// open nothing.
var openBrowser = func(url string) {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	if path, err := exec.LookPath(name); err == nil {
		cmd := exec.Command(path, url)
		if cmd.Start() == nil {
			go func() { _ = cmd.Wait() }()
		}
	}
}

// searchField is the text the keys edit, or nil on the login page.
func (m *model) searchField() *string {
	switch {
	case m.sp.ClientID() == "":
		return &m.search.id
	case !m.loggingIn():
		return &m.search.query
	}
	return nil
}

// loggingIn reports whether the login page is up: there is no login, or a new
// one is on its way.
func (m *model) loggingIn() bool { return !m.sp.LoggedIn() || m.search.login != nil }

// spotifyLogin is l: it opens the search view and starts a login there, or a
// new one when the login in hand cannot read what is playing.
func (m *model) spotifyLogin() {
	m.setView(viewSearch)
	switch {
	case m.view != viewSearch || m.sp.ClientID() == "":
	case m.sp.CanRead():
		m.notify("already logged in to Spotify", noticeFor)
	default:
		m.startLogin()
	}
}

// searchKey takes a key on the search view. While there is a text field every
// character is text; on the login page the usual hotkeys still work.
func (m *model) searchKey(ev keyEvent) bool {
	s := &m.search
	field := m.searchField()
	switch ev.kind {
	case kRune:
		if field != nil {
			m.searchType(field, string(ev.r))
			return true
		}
		switch ev.r {
		case 'c', 'C':
			if s.login == nil {
				m.failNotice(m.sp.Forget(), "enter the new client ID")
				s.id = ""
				return true
			}
			m.pending = append(m.pending, tea.SetClipboard(s.login.URL))
			m.notify("login link copied", noticeFor)
			return true
		}
		return false
	case kBackspace:
		if field != nil {
			if rs := []rune(*field); len(rs) > 0 {
				*field = string(rs[:len(rs)-1])
			}
		}
	case kCtrl:
		switch {
		case ev.r == 'n' && len(s.results) > 0:
			m.queueSelected()
		case ev.r == 'u' && field != nil:
			*field = ""
		case ev.r == 'l' && !m.loggingIn():
			if !m.sp.CanRead() {
				m.startLogin() // the old login serves until the new one is in
				return true
			}
			m.failNotice(m.sp.Logout(), "logged out of Spotify")
			m.search = searchState{seq: s.seq}
		}
	case kUp:
		s.sel = max(s.sel-1, 0)
	case kDown:
		s.sel = max(min(s.sel+1, len(s.results)-1), 0)
	case kEnter:
		m.searchEnter()
	case kEsc:
		if s.cancel != nil {
			s.cancel()
			s.login, s.cancel = nil, nil
			m.notify("login cancelled", noticeFor)
			return true
		}
		return false
	case kTab, kBackTab:
		return false
	}
	return true
}

// searchType appends printable text to a field, up to its bound.
func (m *model) searchType(field *string, text string) {
	// not Bounded: it trims, which would swallow the space being typed
	rs := []rune(*field + protocol.Printable(text))
	*field = string(rs[:min(len(rs), maxQuery)])
}

// searchPaste takes a paste: into the text field, or as the address the
// browser ended on while a login waits.
func (m *model) searchPaste(text string) {
	switch field := m.searchField(); {
	case field != nil:
		m.searchType(field, strings.TrimSpace(text))
	case m.search.login != nil:
		m.failNotice(m.search.login.Submit(text), "finishing the login…")
	default:
		m.notify("press enter to start the login first", noticeFor)
	}
}

// failNotice prints err as a warning, or done when there is none.
func (m *model) failNotice(err error, done string) {
	if err != nil {
		m.notifyWarn(err.Error(), noticeForFail)
	} else if done != "" {
		m.notify(done, noticeFor)
	}
}

func (m *model) searchEnter() {
	s := &m.search
	switch {
	case m.sp.ClientID() == "":
		m.failNotice(m.sp.SetClientID(strings.ToLower(strings.TrimSpace(s.id))), "client ID saved")
	case m.loggingIn():
		m.startLogin()
	default:
		query := strings.TrimSpace(s.query)
		switch {
		case query == "", m.spotifyHeld():
		case query == s.found && len(s.results) > 0:
			m.playSelected()
		default:
			m.startSearch(query)
		}
	}
}

func (m *model) startLogin() {
	if m.search.login != nil {
		return
	}
	login, err := m.sp.StartLogin()
	if err != nil {
		m.failNotice(err, "")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.search.login, m.search.cancel = login, cancel
	openBrowser(login.URL)
	m.pending = append(m.pending, func() tea.Msg {
		defer cancel()
		return loginDoneMsg{login: login, err: login.Wait(ctx)}
	})
}

func (m *model) startSearch(query string) {
	s := &m.search
	s.seq++
	s.busy = true
	seq, sp := s.seq, m.sp
	m.request(func(ctx context.Context) tea.Msg {
		tracks, err := sp.Search(ctx, query)
		return searchDoneMsg{seq: seq, query: query, tracks: tracks, err: err}
	})
}

// playSelected sends the selected song to the box on the other end of the
// tunnel, by the device ID its own Spotify engine gave: never to a speaker
// picked by name, and never to whichever one is active.
func (m *model) playSelected() {
	if device := m.sendTo(); device != "" {
		track, sp := m.search.results[m.search.sel], m.sp
		m.notify("starting "+track.Name+"…", searchTimeout)
		m.request(func(ctx context.Context) tea.Msg {
			return playDoneMsg{track: track, err: sp.Play(ctx, device, track.URI)}
		})
	}
}

// queueSelected lines the selected song up after the one that is playing.
func (m *model) queueSelected() {
	if m.spotifyHeld() {
		return
	}
	if device := m.sendTo(); device != "" {
		track, sp := m.search.results[m.search.sel], m.sp
		m.request(func(ctx context.Context) tea.Msg {
			return queueDoneMsg{track: track, err: sp.Queue(ctx, device, track.URI)}
		})
	}
}

// sendTo claims the one request slot and names the device to send to, or
// says why nothing can be sent and returns "".
func (m *model) sendTo() string {
	device := m.st.SpotifyDevice()
	switch {
	case m.search.sending:
		return ""
	case !m.st.Snap().Connected:
		m.notifyWarn("not connected to the LP10 yet", noticeForFail)
		return ""
	case device == "":
		m.notifyWarn("still asking the LP10 for its Spotify ID · try again in a moment", noticeForFail)
		return ""
	}
	m.search.sending = true
	return device
}

// searchMsg takes the answer to a request.
func (m *model) searchMsg(msg tea.Msg) {
	s := &m.search
	switch msg := msg.(type) {
	case searchDoneMsg:
		if msg.seq != s.seq || !s.busy {
			return // superseded, or logged out meanwhile
		}
		s.busy = false
		if msg.err != nil {
			m.failNotice(m.asked(msg.err), "")
			return
		}
		s.results, s.found, s.sel = msg.tracks, msg.query, 0
	case playDoneMsg:
		s.sending = false
		m.failNotice(m.asked(msg.err), "sent to "+m.cfg.Name+" · "+msg.track.Name)
		m.pollSoon(time.Now())
	case queueDoneMsg:
		s.sending = false
		m.failNotice(m.asked(msg.err), "queued · "+msg.track.Name)
		m.now.next = nil // so the next look reads the list again
		m.pollSoon(time.Now())
	case loginDoneMsg:
		if msg.login != s.login {
			return // cancelled
		}
		s.login, s.cancel = nil, nil
		m.failNotice(msg.err, "logged in to Spotify")
	}
}

// asked words a request's error for the notice line, and keeps the wait when
// the error is Spotify's 429: a search, a play, a queue or a seek within it
// is not sent (spotifyHeld), as the look at the playback is not.
func (m *model) asked(err error) error {
	if wait, ok := errors.AsType[*spotify.WaitError](err); ok {
		m.now.waitUntil = time.Now().Add(wait.After)
	}
	return requestError(err)
}

// spotifyHeld reports, with a notice, a wait Spotify asked for that is not
// over: sending again inside it only makes the wait longer.
func (m *model) spotifyHeld() bool {
	left := time.Until(m.now.waitUntil)
	if left <= 0 {
		return false
	}
	m.notifyWarn((&spotify.WaitError{After: left.Truncate(time.Second) + time.Second}).Error(), noticeForFail)
	return true
}

// requestError words the one error that is not Spotify's own.
func requestError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return errors.New("no answer from Spotify in time")
	}
	return err
}

// ---- rendering ---------------------------------------------------------------

func (m *model) renderSearch(W int) []string {
	var content []string
	var foot string
	switch {
	case m.sp.ClientID() == "":
		content, foot = m.setupPage(W), "enter save · ctrl+u clear · esc player"
	case m.loggingIn():
		content, foot = m.loginPage(W)
	default:
		return m.resultsPage(W)
	}
	content = append([]string{m.sectionHead("Search Spotify", W), ""}, content...)
	return frameBody(content, []string{"", m.searchFoot(foot, W)}, m.bodyRows(), false)
}

func (m *model) searchFoot(foot string, W int) string {
	foot = Clip(foot, W)
	return spaces(W-DispW(foot)) + m.sty.pens().dmr.render(foot)
}

// wrapped breaks plain text into rows of width W in one pen.
func wrapped(p pen, text string, W int) []string {
	rows := strings.Split(ansi.Wordwrap(text, W, ""), "\n")
	for i, r := range rows {
		rows[i] = p.render(Clip(r, W))
	}
	return rows
}

// balanced is wrapped with the rows evened out: the narrowest width that
// needs no more rows, so a last word does not sit alone under a full row.
func balanced(p pen, text string, W int) []string {
	rows := func(w int) int { // 0 when a word is wider than w
		n := 0
		for r := range strings.SplitSeq(ansi.Wordwrap(text, w, ""), "\n") {
			if DispW(r) > w {
				return 0
			}
			n++
		}
		return n
	}
	w, n := W, rows(W)
	for n > 1 && w > 1 && rows(w-1) == n {
		w--
	}
	return wrapped(p, text, w)
}

// inputRow is a labelled text field with a caret. A text wider than the row
// shows its end, where the typing happens.
func (m *model) inputRow(label, text string, W int) string {
	ps := m.sty.pens()
	room := max(W-DispW(label)-2, 1)
	if w := DispW(text); w > room {
		text = dispWindow(text, w-room, room)
	}
	return ps.acc.render(label) + " " + ps.bri.render(text) + ps.acc.render("▏")
}

func (m *model) setupPage(W int) []string {
	ps := m.sty.pens()
	rows := []string{m.inputRow("Client ID", m.search.id, W), ""}
	rows = append(rows, wrapped(ps.dim, "One-time setup. Spotify wants every app registered, and lp10 uses your own registration:", W)...)
	rows = append(rows, "", osc8(dashboardURL, ps.txt.render(Clip("1  open "+strings.TrimPrefix(dashboardURL, "https://"), W))))
	for _, step := range []string{
		"2  Create app · any name · tick Web API",
		"3  Redirect URI: " + spotify.RedirectURI,
		"4  paste its Client ID here (not the secret)",
	} {
		rows = append(rows, wrapped(ps.txt, step, W)...)
	}
	return append(append(rows, ""), wrapped(ps.dmr, "Playing needs Spotify Premium.", W)...)
}

func (m *model) loginPage(W int) (rows []string, foot string) {
	ps := m.sty.pens()
	login := m.search.login
	if login == nil {
		rows = append(rows, ps.accB.render(Clip("enter  log in to Spotify", W)), "")
		rows = append(rows, wrapped(ps.dim, "You log in on Spotify's own page: lp10 never sees your password. It keeps a login token in its state folder, good for 180 days, that can search, see what is playing and control it.", W)...)
		return rows, "enter log in · c change client ID · esc player"
	}
	rows = append(rows, osc8(login.URL, ps.accB.render(Clip("▸ open the Spotify login page", W))), "")
	rows = append(rows, wrapped(ps.dim, "Click the line above, or press c to copy the link, then agree in the browser.", W)...)
	rows = append(rows, "")
	rows = append(rows, wrapped(ps.txt, "Browser on this computer: lp10 carries on by itself.", W)...)
	rows = append(rows, "")
	rows = append(rows, wrapped(ps.txt, "Browser on another one: it ends on a page that cannot load. That is expected. Copy that page's address and paste it here.", W)...)
	return rows, "waiting for the browser… · c copy link · esc cancel"
}

func (m *model) resultsPage(W int) []string {
	ps := m.sty.pens()
	s := &m.search
	input := m.inputRow("Search", s.query, W)
	query := strings.TrimSpace(s.query)
	current := query != "" && query == s.found

	foot := "enter search · ctrl+l log out · esc player"
	if !m.sp.CanRead() {
		foot = "enter search · ctrl+l new login: cover, position, up next · esc player"
	}
	if current && len(s.results) > 0 {
		foot = "↑↓ select · enter play · ctrl+n play next · esc player"
	}
	top, tail := []string{m.sectionHead("Search Spotify", W), "", input, ""}, []string{"", m.searchFoot(foot, W)}
	if m.bodyRows() < 9 { // a short frame keeps the field and the songs
		top, tail = []string{input}, tail[1:]
	}
	var rows []string
	switch {
	case s.busy:
		rows = wrapped(ps.dim, "searching…", W)
	case current && len(s.results) == 0:
		rows = wrapped(ps.dim, "no songs found", W)
	case s.found == "":
		rows = wrapped(ps.dim, "Type a song, an artist or both, then enter.", W)
	default:
		room := max(m.bodyRows()-len(top)-len(tail), 1)
		first := max(min(s.sel-room/2, len(s.results)-room), 0)
		for i := first; i < min(first+room, len(s.results)); i++ {
			rows = append(rows, m.trackRow(s.results[i], current && i == s.sel, current, W))
		}
	}
	return frameBody(append(top, rows...), tail, m.bodyRows(), false)
}

// trackCells are a song's three cells for a row W wide: the title and who it
// is by and where it is from, both padded to their columns, and the length,
// which goes two columns after them. The search results and the player's
// "Up next" share them, so a song reads the same in both lists.
func trackCells(t spotify.Track, W int) (name, by, length string) {
	length = clockText(t.Duration)
	room := max(W-DispW(length)-2, 2)
	nameW := room * 9 / 20
	by = t.Artists
	if t.Album != "" {
		by += " · " + t.Album
	}
	return padDisp(Clip(t.Name, nameW-2), nameW), padDisp(Clip(by, room-nameW), room-nameW), length
}

// trackRow is one result: the song, who it is by and where it is from, and
// its length. Rows that no longer answer the typed text are dimmed.
func (m *model) trackRow(t spotify.Track, selected, current bool, W int) string {
	ps := m.sty.pens()
	name, by, length := trackCells(t, W-2) // the mark takes two columns
	mark, namePen, byPen := "  ", ps.txt, ps.dim
	switch {
	case selected:
		mark, namePen = "▸ ", ps.accB
	case !current:
		namePen, byPen = ps.dmr, ps.dmr
	}
	return ps.accB.render(mark) + namePen.render(name) + byPen.render(by) + "  " + ps.dmr.render(length)
}
