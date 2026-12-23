package tui

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The help page lists every view's keys and names no removed view or key.
func TestHelpViewListsKeys(t *testing.T) {
	m, _, _ := makeModel(t)
	m.rows, m.cols = 50, 120
	m.key(kr('?'))
	out := clean(render(t, m))
	for _, want := range []string{
		"── Views", "── Playing", "── Sound", "── System", "── Search", "── Everywhere",
		"1 · 2 · 3 · 4", "playing · search · sound · system", "play / pause", "next · previous track",
		"tab · shift+tab", "play / pause too, on the player", "change the client ID · copy the link",
		"mute (in the device: the level stays where it is)", "sleep timer", "ask the vendor's manifest about updates",
		"esc · q · ? back to the player",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("help page missing %q", want)
		}
	}
	for _, gone := range []string{"services", "logs", "night", "bedtime", "remaining"} {
		if strings.Contains(strings.ToLower(out), gone) {
			t.Errorf("help page names the removed %q:\n%s", gone, out)
		}
	}
	// every key line fits the narrowest frame: clipped, never wider
	assertWithin(t, "help at the narrowest", m.renderHelp(MiniCols-2*margin), MiniCols-2*margin)
}

// The playback keys reach the player from every view: a track can be paused
// from the diagnostics without leaving them.
func TestPlaybackKeysWorkAcrossViews(t *testing.T) {
	m, _, collect := makeModel(t)
	for _, v := range []view{viewEQ, viewDiag, viewHelp} {
		m.setView(v)
		for _, r := range " np+-m" {
			m.key(kr(r))
		}
		if got := wire(collect()); !slices.Equal(got[:3], []string{"POP", "NXT", "PRE"}) || len(got) != 6 {
			t.Errorf("playback keys in %s sent %v", viewNames[v], got)
		}
		if m.view != v {
			t.Errorf("a playback key left %s", viewNames[v])
		}
		m.key(kr('m')) // unmute again
		collect()
	}
	if lbl, _ := m.sleepLabel(time.Now()); lbl != "" {
		t.Errorf("no s was pressed, yet the sleep timer reads %q", lbl)
	}
}

// The footer rotates a second page of rarer keys for four seconds in sixteen.
func TestFooterRotation(t *testing.T) {
	m, _, _ := makeModel(t)
	m.scroll = 0
	first := stripANSI(m.renderPlayer(m.st.Snap(), time.Now(), 120)[m.bodyRows()-1])
	m.scroll = 130
	second := stripANSI(m.renderPlayer(m.st.Snap(), time.Now(), 120)[m.bodyRows()-1])
	if !strings.Contains(first, "space play/pause") || !strings.Contains(second, "S cancel it") || first == second {
		t.Errorf("footer pages:\n%q\n%q", first, second)
	}
	m.scroll = 160
	if got := stripANSI(m.renderPlayer(m.st.Snap(), time.Now(), 120)[m.bodyRows()-1]); got != first {
		t.Errorf("footer should be back on the first page: %q", got)
	}
}

// The tabs name the four views with the one on show lit, fall back to bare
// numbers, and leave a header with no room for those.
func TestTabsAdaptToWidth(t *testing.T) {
	m, _, _ := makeModel(t)
	m.view = viewSearch
	const full = " 1 playing  2 search  3 sound  4 system "
	for _, c := range []struct {
		room int
		want string
	}{{DispW(full), full}, {DispW(full) - 1, " 1  2  3  4 "}, {numeralTabsW, " 1  2  3  4 "}, {numeralTabsW - 1, ""}} {
		s, w := m.tabs(c.room)
		if plain := stripANSI(s); plain != c.want || w != DispW(plain) {
			t.Errorf("tabs(%d) = %q (%d), want %q", c.room, plain, w, c.want)
		}
	}
	lit := func(label string) string { return m.sty.pens().segOn.render(label) }
	if s, _ := m.tabs(80); !strings.Contains(s, lit(" 2 search ")) || strings.Contains(s, lit(" 1 playing ")) {
		t.Errorf("only search should be lit: %q", s)
	}
	m.view = viewHelp
	if s, _ := m.tabs(80); strings.Contains(s, lit(" 1 playing ")) || strings.Contains(s, lit(" 2 search ")) {
		t.Errorf("help lights no tab: %q", s)
	}
	for v := range viewHelp + 1 {
		m.view = v
		m.rows, m.cols = 40, 120
		if header, _, _ := strings.Cut(clean(render(t, m)), "\n"); !strings.Contains(header, full) {
			t.Errorf("%s header lacks the tabs: %q", viewNames[v], header)
		}
	}
}
