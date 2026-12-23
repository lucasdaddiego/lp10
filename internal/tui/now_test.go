// What is playing, by the tunnel and by Spotify together (now.go).

package tui

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
)

func apiSong(n, name string) string {
	return fmt.Sprintf(`{"uri":"spotify:track:%s","name":"%s","duration_ms":200000,"artists":[{"name":"Band %s"}],"album":{"name":"Album %s","images":[{"url":"https://covers/%s"}]}}`,
		strings.Repeat(n, 22), name, n, n, n)
}

func playerJSON(device, item string, playing bool, ms int) string {
	return fmt.Sprintf(`{"device":{"id":"%s"},"is_playing":%v,"progress_ms":%d,"item":%s}`, device, playing, ms, item)
}

// nowModel is a model logged in to a fake Spotify, on a box whose tunnel has
// not named the song it is playing. Covers are a red square.
func nowModel(t *testing.T) (*model, *protocol.State, *fakeSpotify) {
	t.Helper()
	old := getCover
	getCover = func(_ context.Context, url string) (image.Image, error) {
		if url == "https://covers/X" {
			return nil, errors.New("gone")
		}
		img := image.NewRGBA(image.Rect(0, 0, 64, 64))
		draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{200, 30, 30, 255}), image.Point{}, draw.Src)
		return img, nil
	}
	t.Cleanup(func() { getCover = old })
	m, _, f := searchModel(t)
	logIn(t, m)
	m.st = untitledState()
	m.st.SetSpotifyZC(&protocol.SpotifyZC{DeviceID: testDevice}, 9095)
	m.view, m.covers = viewPlayer, coverBlocks
	m.rows, m.cols = 40, 120
	return m, m.st, f
}

// tick runs one logic tick at now, with every request it leads to.
func tick(m *model, now time.Time) {
	m.nowTick(m.st.Snap(), now)
	flush(m)
}

func flush(m *model) {
	for len(m.pending) > 0 {
		cmds := m.pending
		m.pending = nil
		for _, c := range cmds {
			settle(m, c)
		}
	}
}

// look ticks through a change and the look it asks for.
func look(m *model, now time.Time) time.Time {
	tick(m, now)
	now = now.Add(pollSettle)
	tick(m, now)
	return now
}

// Started mid-song, the player shows what the tunnel cannot tell: the title,
// the cover, the position, what is next.
func TestNowPlayingFromSpotify(t *testing.T) {
	m, st, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Mid Song"), true, 61000)
	f.next = apiSong("B", "Next Song") + "," + apiSong("C", "Third Song") + "," + apiSong("C", "Third Song")
	now := look(m, time.Now())
	out := clean(render(t, m))
	for _, want := range []string{"Mid Song", "Band A", "Album A", "Playing on Spotify", "1:01 ", "3:20", "Up next", "Next Song  Band B", "Third Song"} {
		if !strings.Contains(out, want) {
			t.Errorf("player lacks %q:\n%s", want, out)
		}
	}
	if strings.Count(out, "Third Song") != 1 {
		t.Error("a repeated song in the queue should show once")
	}
	if m.motifLive || !strings.Contains(m.viewContent(), "\x1b[38;2;200;30;30;48;2;200;30;30m▀") {
		t.Error("the cover should be drawn instead of the pattern")
	}
	if m.albumTint() == nil || m.accent() == m.sty.pens().accB {
		t.Error("the meters should take the cover's colour")
	}
	if !strings.Contains(m.viewContent(), "https://open.spotify.com/track/AAAA") {
		t.Error("the title should link to the song")
	}
	// the position moves by itself, without asking again
	looks := f.looks
	tick(m, now.Add(5*time.Second))
	if got := m.now.position(now.Add(5 * time.Second)); got < 65*time.Second || got > 67*time.Second || f.looks != looks {
		t.Errorf("5 s later: position %v, %d more looks", got, f.looks-looks)
	}
	// paused: it stands still, and the song stays on screen
	m.do("toggle")
	at := now.Add(6 * time.Second)
	tick(m, at)
	held := m.now.position(at)
	if got := m.now.position(at.Add(time.Minute)); got != held {
		t.Errorf("paused, the position moved %v -> %v", held, got)
	}
	if out := clean(render(t, m)); !strings.Contains(out, "Mid Song") || !strings.Contains(out, "Paused on Spotify") {
		t.Errorf("paused:\n%s", out)
	}
	// another input: none of it applies any more
	st.ApplyStatus("BT", false, 30, true)
	tick(m, at.Add(time.Second))
	if m.now.pb != nil || strings.Contains(clean(render(t, m)), "Mid Song") {
		t.Error("Bluetooth should not wear Spotify's song")
	}
}

// Paused before lp10 started: the song and its place, not the clock.
func TestNowPausedBeforeTheStart(t *testing.T) {
	m, _, f := nowModel(t)
	m.st = idleState()
	m.st.SetSpotifyZC(&protocol.SpotifyZC{DeviceID: testDevice}, 9095)
	f.player = playerJSON(testDevice, apiSong("A", "Held Song"), false, 30000)
	now := look(m, time.Now())
	if out := clean(render(t, m)); !strings.Contains(out, "Held Song") || !strings.Contains(out, "0:30") || strings.Contains(out, "nothing playing") {
		t.Errorf("paused at the start:\n%s", out)
	}
	// with nothing loaded the clock is right, and Spotify is left alone
	f.player = ""
	tick(m, now.Add(pollPaused))
	looks := f.looks
	for i := range 20 {
		tick(m, now.Add(pollPaused+time.Duration(i)*time.Minute))
	}
	if out := clean(render(t, m)); !strings.Contains(out, "nothing playing") || f.looks != looks {
		t.Errorf("idle: %d more looks\n%s", f.looks-looks, out)
	}
}

// The account plays on another speaker: that is not this LP10's song.
func TestNowIgnoresOtherDevices(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON("someone-elses-speaker", apiSong("A", "Elsewhere"), true, 0)
	look(m, time.Now())
	if out := clean(render(t, m)); strings.Contains(out, "Elsewhere") || !strings.Contains(out, untitledHint) {
		t.Errorf("another device's song:\n%s", out)
	}
}

// The tunnel announces the next song first: the one Spotify had lined up
// shows at once, and an answer that still names the old song is not believed.
func TestNowSongChange(t *testing.T) {
	m, st, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "One"), true, 199000)
	f.next = apiSong("B", "Two")
	now := look(m, time.Now())
	st.ApplyTrackField(protocol.FieldTitle, "Two")
	now = now.Add(time.Second)
	tick(m, now)
	if g := m.playing(st.Snap(), now); g.title != "Two" || g.artist != "Band B" || g.pos > time.Second || m.now.coverURL != "https://covers/B" {
		t.Errorf("on the change: %+v, cover %q", g, m.now.coverURL)
	}
	tick(m, now.Add(pollSettle)) // Spotify still says One
	if m.now.pb.Track.Name != "Two" {
		t.Error("a lagging answer replaced the new song")
	}
	// a song nobody lined up: the tunnel's own words until Spotify answers
	st.ApplyTrackField(protocol.FieldTitle, "Surprise")
	now = now.Add(10 * time.Second)
	tick(m, now)
	if g := m.playing(st.Snap(), now); m.now.pb != nil || g.title != "Surprise" || g.dur != 0 {
		t.Errorf("an unknown song: %+v", g)
	}
}

// ←→ move the song on screen at once and reach Spotify once, when the presses
// stop, on this LP10.
func TestSeek(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Song"), true, 60000)
	look(m, time.Now())
	m.key(ke(kRight))
	m.key(ke(kRight))
	m.key(ke(kLeft))
	now := time.Now()
	if got := m.now.position(now); got < 69*time.Second || got > 72*time.Second {
		t.Errorf("position after +10 +10 -10: %v", got)
	}
	tick(m, now)
	if len(f.took(&f.seeks)) != 0 {
		t.Error("sent before the presses stopped")
	}
	tick(m, now.Add(seekSettle))
	tick(m, now.Add(seekSettle+100*time.Millisecond))
	if got := f.took(&f.seeks); len(got) != 1 || !strings.HasPrefix(got[0], testDevice+" 7") {
		t.Errorf("seeks = %v, want one to about 70 s", got)
	}
	for range 50 {
		m.key(ke(kLeft))
	}
	if got := m.now.position(time.Now()); got > time.Second {
		t.Errorf("← past the start: %v", got)
	}
	for range 50 {
		m.key(ke(kRight))
	}
	if got := m.now.position(time.Now()); got >= 200*time.Second {
		t.Errorf("→ past the end: %v", got)
	}
	// what cannot be moved through says so
	m.now.pb = nil
	m.key(ke(kRight))
	if !strings.Contains(m.notice, "not named this song") {
		t.Errorf("notice %q", m.notice)
	}
	m.st.ApplyStatus("BT", false, 30, true)
	m.key(ke(kRight))
	if !strings.Contains(m.notice, "only Spotify") {
		t.Errorf("notice %q", m.notice)
	}
}

// Told to wait, lp10 waits: not even a change asks sooner.
func TestNowHonoursTheRateLimit(t *testing.T) {
	m, _, f := nowModel(t)
	now := look(m, time.Now())
	m.now.busy = true
	m.nowAnswer(nowMsg{seq: m.now.seq, err: &spotify.WaitError{After: 5 * time.Minute}}, now)
	looks := f.looks
	m.pollSoon(now)
	tick(m, now.Add(4*time.Minute))
	if f.looks != looks {
		t.Error("asked again before the wait was over")
	}
	tick(m, now.Add(6*time.Minute))
	if f.looks != looks+1 {
		t.Errorf("%d looks after the wait, want 1", f.looks-looks)
	}
}

// A cover that cannot be had leaves the pattern, and is not asked for again.
func TestMissingCoverKeepsThePattern(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("X", "Song"), true, 0)
	now := look(m, time.Now())
	render(t, m)
	if !m.motifLive || m.albumTint() != nil {
		t.Error("with no cover the pattern should stay")
	}
	m.nowTick(m.st.Snap(), now.Add(time.Second))
	if len(m.pending) != 0 {
		t.Error("the missing cover was asked for again")
	}
}

// ctrl+n puts the selected song next, on this LP10.
func TestQueueKey(t *testing.T) {
	m, _, f := nowModel(t)
	f.player = playerJSON(testDevice, apiSong("A", "Song"), true, 0)
	look(m, time.Now())
	m.key(kr('/'))
	typeText(m, "first")
	settle(m, press(m, tea.KeyEnter))
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl})
	settle(m, cmd)
	if got := f.took(&f.queued); len(got) != 1 || got[0] != testDevice+" spotify:track:"+strings.Repeat("A", 22) {
		t.Errorf("queued %v", got)
	}
	if m.notice != "queued · First Song" || len(f.took(&f.plays)) != 0 {
		t.Errorf("notice %q, plays %v", m.notice, f.plays)
	}
}

// A login from before the cover keeps searching and playing; the player says
// how to see more, and l gets a new login without losing the old one.
func TestOldLoginIsUpgraded(t *testing.T) {
	m, _, f := nowModel(t)
	path := filepath.Join(t.TempDir(), "spotify.json")
	if err := os.WriteFile(path, []byte(`{"client_id":"`+testClientID+`","refresh_token":"R"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m.sp = spotify.NewAt(path, f.URL, f.URL)
	looks := f.looks
	look(m, time.Now())
	if out := clean(render(t, m)); !strings.Contains(out, loginHint) || f.looks != looks {
		t.Errorf("old login: %d looks\n%s", f.looks-looks, out)
	}
	m.key(kr('l'))
	if m.view != viewSearch || m.search.login == nil {
		t.Fatalf("l: view %s, login %v", viewNames[m.view], m.search.login)
	}
	render(t, m)
	wait := m.pending
	m.pending = nil
	m.key(ke(kEsc))
	for _, c := range wait {
		settle(m, c)
	}
	if !m.sp.LoggedIn() || m.searchField() != &m.search.query {
		t.Error("cancelling should leave the old login working")
	}
	m.key(ke(kEsc))
	m.key(kr('l'))
	if err := m.search.login.Submit(spotify.RedirectURI + "?code=C&state=" + stateOf(m.search.login.URL)); err != nil {
		t.Fatal(err)
	}
	flush(m)
	if !m.sp.CanRead() {
		t.Errorf("after the new login: notice %q", m.notice)
	}
}

func stateOf(loginURL string) string {
	_, rest, _ := strings.Cut(loginURL, "state=")
	state, _, _ := strings.Cut(rest, "&")
	return state
}

// An image goes to the terminal once per cover and size, outside the frame.
func TestPixelCoverIsSentOnce(t *testing.T) {
	m, _, f := nowModel(t)
	m.covers = coverPixels
	f.player = playerJSON(testDevice, apiSong("A", "Song"), true, 0)
	look(m, time.Now())
	if out := render(t, m); strings.Contains(out, "\x1b_G") || !strings.HasPrefix(m.kittyTx, "\x1b_G") {
		t.Fatal("the image should wait beside the frame, not in it")
	}
	if _, cmd := m.Update(frameMsg{}); cmd == nil || m.kittyTx != "" {
		t.Error("the next update should send it")
	}
	render(t, m)
	if m.kittyTx != "" {
		t.Error("an unchanged cover was sent again")
	}
	m.cols = 100
	render(t, m)
	if m.kittyTx == "" {
		t.Error("a new size needs a new image")
	}
}

func TestDetectCoverMode(t *testing.T) {
	for _, c := range []struct {
		env     map[string]string
		profile colorprofile.Profile
		want    coverMode
	}{
		{map[string]string{"TERM": "foot"}, colorprofile.TrueColor, coverBlocks},
		{map[string]string{"TERM": "xterm-ghostty"}, colorprofile.TrueColor, coverPixels},
		{map[string]string{"KITTY_WINDOW_ID": "1"}, colorprofile.TrueColor, coverPixels},
		{map[string]string{"KITTY_WINDOW_ID": "1", "TMUX": "x"}, colorprofile.TrueColor, coverBlocks},
		{map[string]string{"TERM": "xterm-ghostty"}, colorprofile.ANSI, coverNone},
	} {
		if got := detectCoverMode(func(k string) string { return c.env[k] }, c.profile); got != c.want {
			t.Errorf("%v at %v: mode %d, want %d", c.env, c.profile, got, c.want)
		}
	}
}

// A cover that is not square keeps its shape, centred in the box.
func TestBlockCoverKeepsItsShape(t *testing.T) {
	m, _, _ := makeModel(t)
	wide := image.NewRGBA(image.Rect(0, 0, 200, 100))
	lines := m.blockCover(wide, 40, 20)
	drawn := 0
	for _, ln := range lines {
		if visWidth(ln) != 40 {
			t.Errorf("row %d wide", visWidth(ln))
		}
		if strings.Contains(ln, "▀") {
			drawn++
		}
	}
	if len(lines) != 20 || drawn != 10 {
		t.Errorf("%d rows, %d drawn; want 20 and 10", len(lines), drawn)
	}
}
