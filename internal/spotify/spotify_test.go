package spotify

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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
