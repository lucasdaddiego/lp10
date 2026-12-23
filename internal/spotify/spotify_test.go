package spotify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	testID  = "0123456789abcdef0123456789abcdef"
	testURI = "spotify:track:0123456789ABCDEFGHIJab"
)

// fake is Spotify's accounts and API hosts in one server.
type fake struct {
	*httptest.Server
	token func(w http.ResponseWriter, form url.Values)
	api   func(w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T) *fake {
	f := &fake{}
	f.token = func(w http.ResponseWriter, _ url.Values) {
		io.WriteString(w, `{"access_token":"A1","refresh_token":"R1","expires_in":3600}`)
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/token" {
			_ = r.ParseForm()
			f.token(w, r.PostForm)
			return
		}
		f.api(w, r)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fake) client(path string) *Client { return NewAt(path, f.URL, f.URL) }

func (f *fake) loggedIn(t *testing.T, path string) *Client {
	t.Helper()
	c := f.client(path)
	if err := c.store(saved{ClientID: testID, RefreshToken: "R0"}, "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	return c
}

func tokenError(w http.ResponseWriter, code string) {
	w.WriteHeader(http.StatusBadRequest)
	io.WriteString(w, `{"error":"`+code+`"}`)
}

// The whole login through the loopback listener: the page's challenge matches
// the verifier sent with the code, no secret goes out, and the refresh token
// is saved privately and read back by the next run.
func TestLoginThroughTheBrowser(t *testing.T) {
	f := newFake(t)
	var form url.Values
	reply := f.token
	f.token = func(w http.ResponseWriter, v url.Values) { form = v; reply(w, v) }
	path := filepath.Join(t.TempDir(), "spotify.json")
	c := f.client(path)
	if _, err := c.StartLogin(); err == nil {
		t.Fatal("a login started with no client ID")
	}
	if err := c.SetClientID(testID); err != nil {
		t.Fatal(err)
	}
	l, err := c.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(l.URL)
	q := u.Query()
	if u.Path != "/authorize" || q.Get("client_id") != testID || q.Get("scope") != scope || q.Get("code_challenge_method") != "S256" {
		t.Errorf("login page = %s", l.URL)
	}
	done := make(chan error, 1)
	go func() { done <- l.Wait(context.Background()) }()

	back := q.Get("redirect_uri")
	// a request that does not carry this attempt's state changes nothing
	if resp, err := http.Get(back + "?code=EVIL&state=wrong"); err != nil || resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a foreign state: %v %v, want 400", resp, err)
	}
	if resp, err := http.Get(back + "?code=C1&state=" + q.Get("state")); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("callback: %v %v", resp, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(form.Get("code_verifier")))
	if form.Get("code") != "C1" || form.Get("redirect_uri") != back || form.Has("client_secret") ||
		base64.RawURLEncoding.EncodeToString(sum[:]) != q.Get("code_challenge") {
		t.Errorf("token request = %v", form)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("login file: %v %v, want 0600", fi, err)
	}
	if b, _ := os.ReadFile(path); strings.Contains(string(b), "A1") || !strings.Contains(string(b), "R1") {
		t.Errorf("login file = %s, want the refresh token and not the access token", b)
	}
	if again := New(path); !again.LoggedIn() || again.ClientID() != testID {
		t.Error("the next run should be logged in")
	}
}

// With the browser on another machine its last address is pasted instead.
func TestLoginByPaste(t *testing.T) {
	c := newFake(t).client("")
	_ = c.SetClientID(testID)
	l, err := c.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "hello", "https://open.spotify.com/track/x", RedirectURI + "?code=C&state=other", RedirectURI + "?state=" + l.state} {
		if l.Submit(bad) == nil {
			t.Errorf("Submit(%q) was accepted", bad)
		}
	}
	if err := l.Submit(" " + RedirectURI + "?code=C1&state=" + l.state + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := l.Wait(context.Background()); err != nil || !c.LoggedIn() {
		t.Errorf("Wait = %v, logged in %v", err, c.LoggedIn())
	}
}

func TestLoginRefusedOrCancelled(t *testing.T) {
	c := newFake(t).client("")
	_ = c.SetClientID(testID)
	l, _ := c.StartLogin()
	_ = l.Submit(RedirectURI + "?error=access_denied&state=" + l.state)
	if err := l.Wait(context.Background()); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Errorf("declined login: %v", err)
	}
	l, _ = c.StartLogin()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx); !errors.Is(err, context.Canceled) || c.LoggedIn() {
		t.Errorf("cancelled login: %v", err)
	}
}

func TestSearch(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/v1/search" || q.Get("q") != "a & b" || q.Get("type") != "track" || q.Get("limit") != "10" ||
			r.Header.Get("Authorization") != "Bearer A1" {
			t.Errorf("request = %s %v", r.URL, r.Header)
		}
		io.WriteString(w, `{"tracks":{"items":[
			{"uri":"`+testURI+`","name":"So\u001b[31mng","duration_ms":61000,"artists":[{"name":"X"},{"name":"Y"}],"album":{"name":"Z"}},
			{"uri":"`+testURI+`","name":"not here","is_playable":false},
			{"uri":"spotify:episode:bad","name":"not a track"}]}}`)
	}
	got, err := f.loggedIn(t, "").Search(context.Background(), "a & b")
	if err != nil || len(got) != 1 {
		t.Fatalf("Search = %+v, %v; want the one playable track", got, err)
	}
	if tr := got[0]; tr.URI != testURI || strings.Contains(tr.Name, "\x1b") || tr.Artists != "X, Y" || tr.Album != "Z" || tr.Duration != 61*time.Second {
		t.Errorf("track = %+v", tr)
	}
}

// A song goes to the device named, and an unknown device is never replaced by
// whichever one is active.
func TestPlayTargetsTheDevice(t *testing.T) {
	f := newFake(t)
	calls := 0
	f.api = func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body struct{ URIs []string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPut || r.URL.Path != "/v1/me/player/play" || len(body.URIs) != 1 || body.URIs[0] != testURI {
			t.Errorf("request = %s %s %v", r.Method, r.URL, body)
		}
		if r.URL.Query().Get("device_id") != "dev1" {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":{"status":404,"message":"Device not found"}}`)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
	c := f.loggedIn(t, "")
	if err := c.Play(context.Background(), "dev1", testURI); err != nil {
		t.Error(err)
	}
	if err := c.Play(context.Background(), "gone", testURI); !errors.Is(err, ErrNoDevice) {
		t.Errorf("unlisted device: %v", err)
	}
	if err := c.Play(context.Background(), "", testURI); !errors.Is(err, ErrNoDevice) || calls != 2 {
		t.Errorf("no device: %v after %d calls, want it refused unsent", err, calls)
	}
}

func TestAPIErrors(t *testing.T) {
	f := newFake(t)
	c := f.loggedIn(t, "")
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{403, `{"error":{"message":"Player command failed","reason":"PREMIUM_REQUIRED"}}`, "Premium"},
		{403, `{"error":{"message":"User not registered"}}`, "User not registered"},
		{429, ``, "wait 7s"},
		{502, `<html>`, "HTTP 502"},
		{200, `<html>`, "unreadable"},
	} {
		f.api = func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}
		if _, err := c.Search(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%d %s: %v, want %q", tc.status, tc.body, err, tc.want)
		}
		if !c.LoggedIn() {
			t.Fatalf("%d logged the user out", tc.status)
		}
	}
}

// A rejected access token is refreshed once and the request repeated; the
// rotated refresh token is saved.
func TestRefreshOnUnauthorized(t *testing.T) {
	f := newFake(t)
	path := filepath.Join(t.TempDir(), "spotify.json")
	n := 0
	f.token = func(w http.ResponseWriter, v url.Values) {
		n++
		if want := []string{"R0", "R1"}[n-1]; v.Get("refresh_token") != want {
			t.Errorf("refresh %d used %q, want %q", n, v.Get("refresh_token"), want)
		}
		io.WriteString(w, []string{`{"access_token":"A1","refresh_token":"R1","expires_in":3600}`, `{"access_token":"A2","expires_in":3600}`}[n-1])
	}
	f.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer A2" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		io.WriteString(w, `{}`)
	}
	c := f.loggedIn(t, path)
	if _, err := c.Search(context.Background(), "x"); err != nil || n != 2 {
		t.Fatalf("Search = %v after %d refreshes", err, n)
	}
	if got := New(path).saved.RefreshToken; got != "R1" {
		t.Errorf("saved refresh token %q, want the rotated one kept", got)
	}
}

// A dead refresh token ends the login; a server fault does not. A token that
// another lp10 rotated is picked up from the file.
func TestRefreshFailures(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) }
	path := filepath.Join(t.TempDir(), "spotify.json")

	f.token = func(w http.ResponseWriter, _ url.Values) { w.WriteHeader(http.StatusServiceUnavailable) }
	c := f.loggedIn(t, path)
	if _, err := c.Search(context.Background(), "x"); err == nil || !c.LoggedIn() {
		t.Errorf("a 503: %v, logged in %v; want the login kept", err, c.LoggedIn())
	}
	f.token = func(w http.ResponseWriter, v url.Values) {
		if v.Get("refresh_token") != "R9" {
			tokenError(w, "invalid_grant")
			return
		}
		io.WriteString(w, `{"access_token":"A9","expires_in":3600}`)
	}
	other := f.client(path)
	_ = other.store(saved{ClientID: testID, RefreshToken: "R9"}, "", time.Time{})
	if _, err := c.Search(context.Background(), "x"); err != nil {
		t.Errorf("the other run's token was not used: %v", err)
	}
	c = f.loggedIn(t, path)
	if _, err := c.Search(context.Background(), "x"); !errors.Is(err, ErrLogin) || c.LoggedIn() || c.ClientID() != testID {
		t.Errorf("a dead token: %v, logged in %v, id %q", err, c.LoggedIn(), c.ClientID())
	}
}

func TestSavedFileIsChecked(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spotify.json")
	for _, body := range []string{"", "[]", `{"client_id":"nope","refresh_token":"R"}`} {
		_ = os.WriteFile(path, []byte(body), 0o600)
		if c := New(path); c.LoggedIn() || c.ClientID() != "" {
			t.Errorf("%q was taken for a login", body)
		}
	}
	if New("").SetClientID("short") == nil {
		t.Error("a malformed client ID was accepted")
	}
}

// The playback state names the device, the position and the cover; an empty
// 204 means nothing is loaded. A song and an episode both read.
func TestPlayerAndUpNext(t *testing.T) {
	f := newFake(t)
	c := f.loggedIn(t, "")
	f.api = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/me/player/queue" {
			io.WriteString(w, `{"queue":[{"uri":"spotify:episode:e1","name":"Ep","show":{"name":"Show"},"images":[{"url":"http://plain"},{"url":"https://c/2"}]}]}`)
			return
		}
		io.WriteString(w, `{"device":{"id":"dev1"},"is_playing":true,"progress_ms":61000,"item":{"uri":"`+testURI+`","name":"N","duration_ms":120000,"artists":[{"name":"A"}],"album":{"name":"B","images":[{"url":"https://c/1"},{"url":"https://c/small"}]}}}`)
	}
	p, err := c.Player(context.Background())
	if err != nil || p == nil || p.DeviceID != "dev1" || !p.Playing || p.Position != 61*time.Second || p.Track.Cover != "https://c/1" ||
		p.Track.Link() != "https://open.spotify.com/track/0123456789ABCDEFGHIJab" {
		t.Errorf("Player = %+v, %v", p, err)
	}
	next, err := c.UpNext(context.Background())
	if err != nil || len(next) != 1 || next[0].Artists != "Show" || next[0].Cover != "https://c/2" {
		t.Errorf("UpNext = %+v, %v", next, err)
	}
	f.api = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	if p, err := c.Player(context.Background()); p != nil || err != nil {
		t.Errorf("nothing loaded: %+v, %v", p, err)
	}
}

func TestQueueAndSeek(t *testing.T) {
	f := newFake(t)
	c := f.loggedIn(t, "")
	var got []string
	f.api = func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Method+" "+r.URL.Path+" "+r.URL.Query().Encode())
		w.WriteHeader(http.StatusNoContent)
	}
	if err := c.Queue(context.Background(), "d", testURI); err != nil {
		t.Error(err)
	}
	if err := c.Seek(context.Background(), "d", -time.Second); err != nil {
		t.Error(err)
	}
	want := []string{"POST /v1/me/player/queue device_id=d&uri=" + url.QueryEscape(testURI), "PUT /v1/me/player/seek device_id=d&position_ms=0"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("sent %v, want %v", got, want)
	}
	f.api = func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"message":"Player command failed: No active device found","reason":"NO_ACTIVE_DEVICE"}}`)
	}
	if err := c.Queue(context.Background(), "d", testURI); !errors.Is(err, ErrIdle) {
		t.Errorf("queue on an idle box: %v", err)
	}
}

// SkipTo sends "next" once for each song up to the one asked for, counted on
// the list as it is now: the nearest to the row it was seen in when a song is
// there twice, and nothing at all when it is gone. A skip that Spotify takes
// and the box does not make is made up for; a refusal ends it.
func TestSkipTo(t *testing.T) {
	settle := skipSettle
	skipSettle = time.Millisecond
	t.Cleanup(func() { skipSettle = settle })
	f := newFake(t)
	c := f.loggedIn(t, "")
	songs := []string{"now", "a", "b", "c", "a", "d", "e"}
	var pos, skips, refuseAt int
	var lost func(skip int) bool // accepted, and without effect
	f.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/me/player/queue" {
			var queue []string
			for _, s := range songs[pos+1:] {
				queue = append(queue, `{"uri":"`+s+`"}`)
			}
			io.WriteString(w, `{"currently_playing":{"uri":"`+songs[pos]+`"},"queue":[`+strings.Join(queue, ",")+`]}`)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/me/player" {
			io.WriteString(w, `{"shuffle_state":true,"context":{"uri":"spotify:playlist:p"}}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/me/player/next" || r.URL.Query().Get("device_id") != "d" {
			t.Errorf("sent %s %s", r.Method, r.URL)
		}
		if skips++; skips == refuseAt {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		if !lost(skips) {
			pos++
		}
		w.WriteHeader(http.StatusNoContent)
	}
	none := func(int) bool { return false }
	for _, tc := range []struct {
		name, uri string
		at        int
		lost      func(int) bool
		pos       int
		skips     int
		err       error
	}{
		{"two on", "b", 1, none, 2, 2, nil},
		{"wrong row, right song", "c", 0, none, 3, 3, nil},
		{"the first of two", "a", 0, none, 1, 1, nil},
		{"gone", "gone", 0, none, 0, 0, ErrNotNext},
		{"one lost on the way", "e", 5, func(n int) bool { return n == 3 }, 6, 7, nil},
		{"one lost in each of two rounds", "e", 5, func(n int) bool { return n == 3 || n == 7 }, 6, 8, nil},
		{"all lost", "b", 1, func(int) bool { return true }, 0, 6, errSkipShort},
	} {
		pos, skips, lost = 0, 0, tc.lost
		if err := c.SkipTo(context.Background(), "d", tc.uri, tc.at); !errors.Is(err, tc.err) || skips != tc.skips || pos != tc.pos {
			t.Errorf("%s: %v at %d after %d skips, want %v at %d after %d", tc.name, err, pos, skips, tc.err, tc.pos, tc.skips)
		}
	}
	pos, skips, lost, refuseAt = 0, 0, none, 2
	var wait *WaitError
	if err := c.SkipTo(context.Background(), "d", "c", 2); !errors.As(err, &wait) || skips != 2 {
		t.Errorf("refused on the way: %v after %d skips, want the wait after 2", err, skips)
	}
	skips = 0
	if err := c.SkipTo(context.Background(), "", "a", 0); !errors.Is(err, ErrNoDevice) || skips != 0 {
		t.Errorf("no device: %v after %d skips", err, skips)
	}
}

// With shuffle off a song further on is started inside its album or playlist
// when it is known to be in there, for one command and no song in between.
// Whatever stands in the way of that, the skips still get there.
func TestSkipToStartsInTheContext(t *testing.T) {
	settle := skipSettle
	skipSettle = time.Millisecond
	t.Cleanup(func() { skipSettle = settle })
	f := newFake(t)
	c := f.loggedIn(t, "")
	songs := []string{"now", "a", "b", "c", "d"}
	var player, body string
	var total, pos, skips, pages, playStatus, pageStatus int
	f.api = func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/me/player/queue":
			var queue []string
			for _, s := range songs[pos+1:] {
				queue = append(queue, `{"uri":"`+s+`","album":{"uri":"spotify:album:x"}}`)
			}
			io.WriteString(w, `{"currently_playing":{"uri":"`+songs[pos]+`"},"queue":[`+strings.Join(queue, ",")+`]}`)
		case "GET /v1/me/player":
			io.WriteString(w, player)
		case "GET /v1/playlists/p/items":
			pages++
			if pageStatus != 0 {
				w.WriteHeader(pageStatus)
				return
			}
			items := `{"item":{"uri":"other"}}`
			if r.URL.Query().Get("offset") == "50" {
				items = `{"item":null},{"item":{"uri":"d"}}`
			}
			fmt.Fprintf(w, `{"total":%d,"items":[%s]}`, total, items)
		case "PUT /v1/me/player/play":
			b, _ := io.ReadAll(r.Body)
			body = r.URL.Query().Get("device_id") + " " + string(b)
			if playStatus != 0 {
				w.WriteHeader(playStatus)
				return
			}
			pos = 4
			w.WriteHeader(http.StatusNoContent)
		case "POST /v1/me/player/next":
			skips++
			pos++
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("sent %s %s", r.Method, r.URL)
		}
	}
	const album, list = `{"shuffle_state":false,"context":{"uri":"spotify:album:x"}}`, `{"shuffle_state":false,"context":{"uri":"spotify:playlist:p"}}`
	for _, tc := range []struct {
		name, player           string
		total                  int
		playStatus, pageStatus int
		pages, skips           int
		wait                   bool
	}{
		{name: "its album", player: album},
		{name: "another album", player: `{"shuffle_state":false,"context":{"uri":"spotify:album:y"}}`, skips: 4},
		{name: "shuffled", player: `{"shuffle_state":true,"context":{"uri":"spotify:album:x"}}`, skips: 4},
		{name: "shuffle not said", player: `{"context":{"uri":"spotify:album:x"}}`, skips: 4},
		{name: "no context", player: `{"shuffle_state":false,"context":null}`, skips: 4},
		{name: "a short playlist", player: list, total: 80, pages: 2},
		{name: "not in the playlist", player: list, total: 40, pages: 1, skips: 4},
		{name: "a long playlist", player: list, total: 2139, pages: 1, skips: 4},
		{name: "a playlist not to be read", player: list, pageStatus: 403, pages: 1, skips: 4},
		{name: "the start refused", player: album, playStatus: 404, skips: 4},
		{name: "told to wait", player: album, playStatus: 429, wait: true},
	} {
		player, total, playStatus, pageStatus = tc.player, tc.total, tc.playStatus, tc.pageStatus
		pos, skips, pages, body = 0, 0, 0, ""
		err := c.SkipTo(context.Background(), "dev", "d", 3)
		var wait *WaitError
		if errors.As(err, &wait) != tc.wait || !tc.wait && (err != nil || pos != 4) || skips != tc.skips || pages != tc.pages {
			t.Errorf("%s: %v at %d, %d skips, %d pages; want %d and %d", tc.name, err, pos, skips, pages, tc.skips, tc.pages)
		}
		if tc.name == "its album" && body != `dev {"context_uri":"spotify:album:x","offset":{"uri":"d"}}` {
			t.Errorf("the start sent %s", body)
		}
	}
	// the very next song is one "next", with nothing asked
	player, pos, skips, body = album, 0, 0, ""
	if err := c.SkipTo(context.Background(), "dev", "a", 0); err != nil || skips != 1 || body != "" {
		t.Errorf("the next song: %v, %d skips, start %q", err, skips, body)
	}
}

// With a song in the list twice, the row it was picked in tells which.
func TestNearest(t *testing.T) {
	list := []Track{{URI: "a"}, {URI: "b"}, {URI: "a"}}
	for _, tc := range []struct {
		uri      string
		at, want int
	}{{"a", 0, 0}, {"a", 1, 0}, {"a", 2, 2}, {"a", 9, 2}, {"b", 0, 1}, {"c", 0, -1}} {
		if got := Nearest(list, tc.uri, tc.at); got != tc.want {
			t.Errorf("Nearest(%q, %d) = %d, want %d", tc.uri, tc.at, got, tc.want)
		}
	}
}

// A login from before lp10 read the playback state keeps working, and says
// that it cannot read; a new one can, and a refresh does not lose that.
func TestScopeOfTheLogin(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) }
	path := filepath.Join(t.TempDir(), "spotify.json")
	c := f.loggedIn(t, path)
	if c.CanRead() || !c.LoggedIn() {
		t.Error("an old login should be a login without reading")
	}
	l, _ := c.StartLogin()
	_ = l.Submit(RedirectURI + "?code=C&state=" + l.state)
	if err := l.Wait(context.Background()); err != nil || !c.CanRead() {
		t.Fatalf("new login: %v, can read %v", err, c.CanRead())
	}
	again := f.client(path)
	_, _ = again.Search(context.Background(), "x")
	if !again.CanRead() || !New(path).CanRead() {
		t.Error("a refresh lost the scope")
	}
}

// What the user does while a refresh is out stands: its answer must not bring
// back a login that was dropped, nor replace a newer one. The refresh is held
// at the server until the user's step is done.
func TestRefreshDoesNotUndoTheUser(t *testing.T) {
	for _, tc := range []struct {
		name string
		step func(t *testing.T, c *Client) error
		// after the step and the refresh: the saved refresh token, the client
		// ID, and whether the search that started the refresh still went out
		token, id string
		searched  bool
	}{
		{"logout", func(_ *testing.T, c *Client) error { return c.Logout() }, "", testID, false},
		{"forget", func(_ *testing.T, c *Client) error { return c.Forget() }, "", "", false},
		{"client ID", func(_ *testing.T, c *Client) error { return c.SetClientID(strings.Repeat("a", 32)) }, "", strings.Repeat("a", 32), false},
		{"login", func(t *testing.T, c *Client) error {
			l, err := c.StartLogin()
			if err != nil {
				t.Fatal(err)
			}
			if err := l.Submit(RedirectURI + "?code=C&state=" + l.state); err != nil {
				t.Fatal(err)
			}
			return l.Wait(context.Background())
		}, "RL", testID, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			path := filepath.Join(t.TempDir(), "spotify.json")
			c := f.loggedIn(t, path)
			asked, release := make(chan struct{}), make(chan struct{})
			f.token = func(w http.ResponseWriter, v url.Values) {
				if v.Get("grant_type") == "authorization_code" {
					io.WriteString(w, `{"access_token":"AL","refresh_token":"RL","expires_in":3600}`)
					return
				}
				close(asked)
				<-release
				io.WriteString(w, `{"access_token":"A1","refresh_token":"R1","expires_in":3600}`)
			}
			var bearer atomic.Value
			f.api = func(w http.ResponseWriter, r *http.Request) {
				bearer.Store(r.Header.Get("Authorization"))
				io.WriteString(w, `{}`)
			}
			done := make(chan error, 1)
			go func() {
				_, err := c.Search(context.Background(), "x")
				done <- err
			}()
			<-asked
			if err := tc.step(t, c); err != nil {
				t.Fatal(err)
			}
			close(release)
			err := <-done
			if tc.searched {
				if err != nil || bearer.Load() != "Bearer AL" {
					t.Errorf("search = %v with %v, want it sent with the new login's token", err, bearer.Load())
				}
			} else if !errors.Is(err, ErrLogin) || bearer.Load() != nil {
				t.Errorf("search = %v with %v, want it refused unsent", err, bearer.Load())
			}
			for _, got := range []*Client{c, New(path)} {
				if got.saved.RefreshToken != tc.token || got.ClientID() != tc.id {
					t.Errorf("held %q under %q, want %q under %q", got.saved.RefreshToken, got.ClientID(), tc.token, tc.id)
				}
			}
		})
	}
}

// A token the file gained while the one before it was being refused is tried
// too: the login is ended only right after a look at the file.
func TestRefusedTokenReadsTheFileAgain(t *testing.T) {
	f := newFake(t)
	f.api = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) }
	path := filepath.Join(t.TempDir(), "spotify.json")
	c := f.loggedIn(t, path) // holds R0
	other := f.client(path)
	_ = other.store(saved{ClientID: testID, RefreshToken: "R8"}, "", time.Time{})
	var tried []string
	f.token = func(w http.ResponseWriter, v url.Values) {
		tried = append(tried, v.Get("refresh_token"))
		switch v.Get("refresh_token") {
		case "R8": // the other lp10 refreshes again while this one is refused
			_ = other.store(saved{ClientID: testID, RefreshToken: "R9"}, "", time.Time{})
			tokenError(w, "invalid_grant")
		case "R9":
			io.WriteString(w, `{"access_token":"A9","expires_in":3600}`)
		default:
			tokenError(w, "invalid_grant")
		}
	}
	if _, err := c.Search(context.Background(), "x"); err != nil || !c.LoggedIn() {
		t.Errorf("Search = %v, logged in %v after trying %v; want R0, R8, R9 and the login kept", err, c.LoggedIn(), tried)
	}
	if got := New(path).saved.RefreshToken; got != "R9" {
		t.Errorf("the file holds %q, want the other run's R9 left in place", got)
	}
}

// A busy accounts server is not a failed login: a 429 on a refresh carries
// its wait like any other, and a 5xx says nothing about the login.
func TestBusyAccountsServer(t *testing.T) {
	f := newFake(t)
	c := f.loggedIn(t, "")
	f.token = func(w http.ResponseWriter, _ url.Values) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	_, err := c.Search(context.Background(), "x")
	if wait, ok := errors.AsType[*WaitError](err); !ok || wait.After != 7*time.Second || !c.LoggedIn() {
		t.Errorf("a 429 on the refresh: %v, logged in %v; want a 7s wait", err, c.LoggedIn())
	}
	f.token = func(w http.ResponseWriter, _ url.Values) { w.WriteHeader(http.StatusBadGateway) }
	if _, err := c.Search(context.Background(), "x"); err == nil || strings.Contains(err.Error(), "login") || !strings.Contains(err.Error(), "HTTP 502") {
		t.Errorf("a 502 on the refresh: %v, want it worded as a failed request", err)
	}
}

// Requests that all find the access token run out share one refresh: Spotify
// retires a refresh token once used, so a second one would end the login.
func TestOneRefreshServesEveryWaiter(t *testing.T) {
	f := newFake(t)
	c := f.loggedIn(t, "")
	var refreshes atomic.Int32
	asked, release := make(chan struct{}), make(chan struct{})
	f.token = func(w http.ResponseWriter, _ url.Values) {
		if refreshes.Add(1) == 1 {
			close(asked)
		}
		<-release
		io.WriteString(w, `{"access_token":"A1","refresh_token":"R1","expires_in":3600}`)
	}
	f.api = func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, `{}`) }
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range cap(errs) {
		wg.Go(func() {
			_, err := c.Search(context.Background(), "x")
			errs <- err
		})
	}
	<-asked
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Search: %v", err)
		}
	}
	if n := refreshes.Load(); n != 1 {
		t.Errorf("%d refreshes, want one for all", n)
	}
}

// A redirect is never followed: it would carry the access token, or on the
// accounts server the refresh token itself, to wherever it points.
func TestRedirectIsNotFollowed(t *testing.T) {
	var followed atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed.Add(1) }))
	defer elsewhere.Close()
	f := newFake(t)
	f.api = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/v1/search", http.StatusFound)
	}
	c := f.loggedIn(t, "")
	if _, err := c.Search(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "HTTP 302") {
		t.Errorf("a redirected request: %v, want it failed as a 302", err)
	}
	c = f.loggedIn(t, "")
	f.token = func(w http.ResponseWriter, _ url.Values) {
		w.Header().Set("Location", elsewhere.URL+"/api/token")
		w.WriteHeader(http.StatusTemporaryRedirect) // a 307 would send the form again
	}
	if _, err := c.Search(context.Background(), "x"); err == nil || !c.LoggedIn() {
		t.Errorf("a redirected refresh: %v, logged in %v", err, c.LoggedIn())
	}
	if n := followed.Load(); n != 0 {
		t.Errorf("%d requests followed a redirect", n)
	}
}

// The return address answers only while a login waits: once Wait is back,
// however it ended, nothing listens there.
func TestListenerClosesAfterWait(t *testing.T) {
	c := newFake(t).client("")
	_ = c.SetClientID(testID)
	l, err := c.StartLogin()
	if err != nil {
		t.Fatal(err)
	}
	if l.srv == nil {
		t.Skip("no loopback listener on this machine")
	}
	back, _ := url.Parse(l.redirect)
	conn, err := net.Dial("tcp", back.Host)
	if err != nil {
		t.Fatalf("the listener is not up during the login: %v", err)
	}
	conn.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := l.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait = %v", err)
	}
	if conn, err := net.Dial("tcp", back.Host); err == nil {
		conn.Close()
		t.Errorf("%s still listens after the login ended", back.Host)
	}
}
