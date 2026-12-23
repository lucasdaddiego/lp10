package tui

import (
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
)

const (
	testClientID = "0123456789abcdef0123456789abcdef"
	testDevice   = "feedfacefeedfacefeedfacefeedfacefeedface"
)

// fakeSpotify answers logins, searches (two songs, none for "nothing") and
// plays, and records what was played where.
type fakeSpotify struct {
	*httptest.Server
	mu      sync.Mutex
	plays   []string
	queued  []string
	seeks   []string
	skips   int    // how often "next" was sent; each moves next on by one
	current string // the song the last skip led to, as JSON
	player  string // the answer to /v1/me/player ("": nothing loaded)
	next    string // the answer to /v1/me/player/queue
	looks   int    // how often the player was asked for
	nexts   int    // how often the queue was
}

// took returns what list holds, safely.
func (f *fakeSpotify) took(list *[]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(*list)
}

func newFakeSpotify(t *testing.T) *fakeSpotify {
	f := &fakeSpotify{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/token":
			io.WriteString(w, `{"access_token":"A","refresh_token":"R","expires_in":3600}`)
		case "/v1/search":
			if r.URL.Query().Get("q") == "nothing" {
				io.WriteString(w, `{}`)
				return
			}
			io.WriteString(w, `{"tracks":{"items":[
				{"uri":"spotify:track:AAAAAAAAAAAAAAAAAAAAAA","name":"First Song","duration_ms":373866,"artists":[{"name":"A Band"}],"album":{"name":"Album One"}},
				{"uri":"spotify:track:BBBBBBBBBBBBBBBBBBBBBB","name":"漢字 ❤️ `+strings.Repeat("long ", 30)+`","duration_ms":5000,"artists":[{"name":"B"}],"album":{"name":""}}]}}`)
		case "/v1/me/player/play":
			body, _ := io.ReadAll(r.Body)
			f.mu.Lock()
			f.plays = append(f.plays, r.URL.Query().Get("device_id")+" "+string(body))
			f.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		case "/v1/me/player/queue":
			f.mu.Lock()
			defer f.mu.Unlock()
			if r.Method == http.MethodPost {
				f.queued = append(f.queued, r.URL.Query().Get("device_id")+" "+r.URL.Query().Get("uri"))
				w.WriteHeader(http.StatusNoContent)
				return
			}
			f.nexts++
			io.WriteString(w, `{"currently_playing":`+cmp.Or(f.current, "null")+`,"queue":[`+f.next+`]}`)
		case "/v1/me/player/next":
			f.mu.Lock()
			defer f.mu.Unlock()
			if r.Method == http.MethodPost && r.URL.Query().Get("device_id") == testDevice {
				f.skips++
				var queue []json.RawMessage
				if json.Unmarshal([]byte("["+f.next+"]"), &queue) == nil && len(queue) > 0 {
					rest := make([]string, 0, len(queue))
					for _, item := range queue[1:] {
						rest = append(rest, string(item))
					}
					f.current, f.next = string(queue[0]), strings.Join(rest, ",")
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case "/v1/me/player/seek":
			f.mu.Lock()
			defer f.mu.Unlock()
			f.seeks = append(f.seeks, r.URL.Query().Get("device_id")+" "+r.URL.Query().Get("position_ms"))
			w.WriteHeader(http.StatusNoContent)
		case "/v1/me/player":
			f.mu.Lock()
			defer f.mu.Unlock()
			f.looks++
			if f.player == "" {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			io.WriteString(w, f.player)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// searchModel is a model on the search view over a fake Spotify; no browser
// is opened.
func searchModel(t *testing.T) (*model, *protocol.State, *fakeSpotify) {
	t.Helper()
	old := openBrowser
	openBrowser = func(string) {}
	t.Cleanup(func() { openBrowser = old })
	f := newFakeSpotify(t)
	m, st, _ := makeModel(t)
	m.sp = spotify.NewAt(filepath.Join(t.TempDir(), "spotify.json"), f.URL, f.URL)
	m.rows, m.cols = 30, 100
	m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if m.view != viewSearch {
		t.Fatal("/ should open the search view")
	}
	return m, st, f
}

// settle runs a command and feeds its messages back, as the program would.
func settle(m *model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			settle(m, c)
		}
	case nil:
	default:
		_, next := m.Update(msg)
		settle(m, next)
	}
}

func typeText(m *model, s string) {
	for _, r := range s {
		m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func press(m *model, code rune) tea.Cmd {
	_, cmd := m.Update(tea.KeyPressMsg{Code: code})
	return cmd
}

// logIn goes through both setup pages the way a user with a browser on
// another machine does.
func logIn(t *testing.T, m *model) {
	t.Helper()
	m.Update(tea.PasteMsg{Content: testClientID + "\n"})
	press(m, tea.KeyEnter)
	wait := press(m, tea.KeyEnter)
	if m.search.login == nil {
		t.Fatalf("no login in progress: notice %q", m.notice)
	}
	u, _ := url.Parse(m.search.login.URL)
	m.Update(tea.PasteMsg{Content: spotify.RedirectURI + "?code=C&state=" + u.Query().Get("state")})
	settle(m, wait)
	if !m.sp.LoggedIn() {
		t.Fatalf("not logged in: notice %q", m.notice)
	}
}

// From nothing to a song on the LP10, inside the TUI all the way: client ID,
// login, search, play.
func TestSearchSetupLoginAndPlay(t *testing.T) {
	m, st, f := searchModel(t)
	if out := clean(render(t, m)); !strings.Contains(out, "Client ID") || !strings.Contains(out, spotify.RedirectURI) {
		t.Errorf("setup page:\n%s", out)
	}
	typeText(m, "nope")
	press(m, tea.KeyEnter)
	if m.sp.ClientID() != "" || !m.noticeWarn {
		t.Errorf("a malformed client ID: %q, notice %q", m.sp.ClientID(), m.notice)
	}
	m.Update(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	logIn(t, m)

	// letters that are hotkeys elsewhere are text here, q and digits included
	typeText(m, "queen 1?")
	if m.view != viewSearch || m.search.query != "queen 1?" {
		t.Fatalf("typed into %s: %q", viewNames[m.view], m.search.query)
	}
	press(m, tea.KeyBackspace)
	settle(m, press(m, tea.KeyEnter))
	if out := clean(render(t, m)); !hasRow(out, "▸ First Song", "A Band · Album One", "6:13") {
		t.Fatalf("results:\n%s", out)
	}
	// the box has not named its device yet: nothing is sent anywhere
	settle(m, press(m, tea.KeyEnter))
	if len(f.plays) != 0 || !strings.Contains(m.notice, "Spotify ID") {
		t.Errorf("played %v with no device ID, notice %q", f.plays, m.notice)
	}
	st.SetSpotifyZC(&protocol.SpotifyZC{DeviceID: testDevice}, 9095)
	st.SetSpotifyZC(nil, 0) // a later unanswered probe does not forget it
	press(m, tea.KeyDown)
	settle(m, press(m, tea.KeyEnter))
	if len(f.plays) != 1 || !strings.HasPrefix(f.plays[0], testDevice+" ") || !strings.Contains(f.plays[0], "BBBB") {
		t.Errorf("plays = %v, want the second song on the box", f.plays)
	}
	if !strings.Contains(m.notice, "sent to LP10 · Living") {
		t.Errorf("notice %q", m.notice)
	}
	// edited text: enter searches again instead of playing an old result
	typeText(m, "x")
	settle(m, press(m, tea.KeyEnter))
	if len(f.plays) != 1 || m.search.found != "queen 1x" {
		t.Errorf("after an edit: plays %v, found %q", f.plays, m.search.found)
	}
}

// Every page keeps the width contract at every size, and the field and the
// selected song survive the shortest frame.
func TestSearchPagesFit(t *testing.T) {
	sizes := [][2]int{{9, 58}, {10, 60}, {13, 70}, {20, 58}, {25, 70}, {40, 120}}
	draw := func(m *model, want string) {
		t.Helper()
		for _, sz := range sizes {
			m.rows, m.cols = sz[0], sz[1]
			if out := clean(render(t, m)); !strings.Contains(out, want) {
				t.Errorf("%v lacks %q:\n%s", sz, want, out)
			}
		}
		m.rows, m.cols = 30, 100
	}
	m, _, _ := searchModel(t)
	draw(m, "Client ID")
	_ = m.sp.SetClientID(testClientID)
	draw(m, "log in to Spotify")
	wait := press(m, tea.KeyEnter)
	draw(m, "open the Spotify login page")
	press(m, tea.KeyEsc)
	settle(m, wait)
	_ = m.sp.Forget()
	logIn(t, m)
	draw(m, "Search")
	typeText(m, "song")
	settle(m, press(m, tea.KeyEnter))
	draw(m, "▸ First Song")
	press(m, tea.KeyDown)
	draw(m, "▸ 漢字")
	typeText(m, strings.Repeat(" más", 60))
	draw(m, "más▏")
}

// esc cancels a waiting login without leaving the view, and leaves it after.
func TestSearchEscCancelsTheLogin(t *testing.T) {
	m, _, _ := searchModel(t)
	_ = m.sp.SetClientID(testClientID)
	wait := press(m, tea.KeyEnter)
	press(m, tea.KeyEsc)
	if m.view != viewSearch || m.search.login != nil {
		t.Fatalf("esc: view %s, login %v", viewNames[m.view], m.search.login)
	}
	settle(m, wait) // the attempt ends, and says nothing more
	if m.notice != "login cancelled" {
		t.Errorf("notice %q", m.notice)
	}
	press(m, tea.KeyEsc)
	if m.view != viewPlayer {
		t.Error("a second esc should go back to the player")
	}
}

func TestSearchOldAnswersAreDropped(t *testing.T) {
	m, _, _ := searchModel(t)
	logIn(t, m)
	typeText(m, "one")
	slow := press(m, tea.KeyEnter)
	typeText(m, " nothing")
	m.search.query = "nothing"
	settle(m, press(m, tea.KeyEnter))
	settle(m, slow)
	if m.search.found != "nothing" || len(m.search.results) != 0 {
		t.Errorf("a late answer replaced a newer one: %q %d", m.search.found, len(m.search.results))
	}
	if out := clean(render(t, m)); !strings.Contains(out, "no songs found") {
		t.Errorf("empty search:\n%s", out)
	}
	// ctrl+l logs out and keeps the client ID; c then clears that too
	m.Update(tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl})
	if m.sp.LoggedIn() || m.sp.ClientID() != testClientID {
		t.Error("ctrl+l should log out and keep the client ID")
	}
	typeText(m, "c")
	if m.sp.ClientID() != "" {
		t.Error("c should clear the client ID")
	}
}
