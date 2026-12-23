package tui

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// 1 2 3 4 pick a view outright; e and i open theirs and close it again; ? is
// the help page, outside the numbered cycle.
func TestViewKeys(t *testing.T) {
	m, _, collect := makeModel(t)
	for _, step := range []struct {
		key  keyEvent
		want view
	}{
		{kr('3'), viewEQ},
		{kr('4'), viewDiag},
		{kr('1'), viewPlayer},
		{kr('4'), viewDiag},
		{kr('4'), viewDiag}, // a number is not a toggle
		{kr('e'), viewEQ},
		{kr('e'), viewPlayer},
		{kr('E'), viewEQ},
		{kr('i'), viewDiag}, // i from another view switches to it
		{kr('I'), viewPlayer},
		{kr('?'), viewHelp},
		{kr('3'), viewEQ},
		{kr('?'), viewHelp},
		{kr('?'), viewPlayer},
	} {
		m.key(step.key)
		if m.view != step.want {
			t.Fatalf("after %q: view %s, want %s", step.key.r, viewNames[m.view], viewNames[step.want])
		}
	}
	if got := collect(); len(got) != 0 {
		t.Errorf("view keys sent %v", wire(got))
	}
}

// tab steps the four numbered views in order and wraps; from the help page
// it steps into the cycle rather than staying put.
func TestTabCyclesTheNumberedViews(t *testing.T) {
	m, _, _ := makeModel(t)
	for i, want := range []view{viewSearch, viewEQ, viewDiag, viewPlayer, viewSearch, viewEQ, viewDiag, viewPlayer} {
		m.key(ke(kTab))
		if m.view != want {
			t.Fatalf("tab %d: view %s, want %s", i+1, viewNames[m.view], viewNames[want])
		}
	}
	m.key(kr('?'))
	m.key(ke(kTab))
	if m.view != viewPlayer {
		t.Errorf("tab from the help page: view %s, want the first of the numbered views", viewNames[m.view])
	}
}

// shift+tab walks the same loop the other way, and from the help page it
// steps to the last numbered view.
func TestShiftTabCyclesTheViewsBackwards(t *testing.T) {
	m, _, _ := makeModel(t)
	for i, want := range []view{viewDiag, viewEQ, viewSearch, viewPlayer, viewDiag} {
		m.key(ke(kBackTab))
		if m.view != want {
			t.Fatalf("shift+tab %d: view %s, want %s", i+1, viewNames[m.view], viewNames[want])
		}
	}
	m.key(kr('?'))
	m.key(ke(kBackTab))
	if m.view != viewDiag {
		t.Errorf("shift+tab from the help page: view %s, want %s", viewNames[m.view], viewNames[viewDiag])
	}
}

// The letters of the removed views and toggles — c (services),
// d (night), b (bedtime), t (remaining/total), 5 (an old view number)
// — are inert now: no command, no view change, no notice, no timer.
func TestRemovedLettersAreInert(t *testing.T) {
	for _, v := range []view{viewPlayer, viewEQ, viewDiag, viewHelp} {
		m, st, collect := makeModel(t)
		m.setView(v)
		before := st.Snap()
		for _, r := range "cdbtCDBT5" {
			if m.key(kr(r)) {
				t.Fatalf("%c quit from %s", r, viewNames[v])
			}
		}
		if got := collect(); len(got) != 0 {
			t.Errorf("%s: removed letters sent %v", viewNames[v], wire(got))
		}
		if m.view != v {
			t.Errorf("%s: a removed letter moved to %s", viewNames[v], viewNames[m.view])
		}
		if m.notice != "" || !m.sleepAt.IsZero() {
			t.Errorf("%s: notice %q, sleep %v", viewNames[v], m.notice, m.sleepAt)
		}
		if after := st.Snap(); after.Playing != before.Playing || after.Muted != before.Muted || after.Vol != before.Vol {
			t.Errorf("%s: the player changed: %+v -> %+v", viewNames[v], before, after)
		}
	}
}

// Off the player the arrows belong to the view: they scroll the diagnostics
// and the help page and never touch the volume or the place in the song.
func TestArrowsBelongToTheView(t *testing.T) {
	m, st, collect := makeModel(t)
	m.rows, m.cols = 24, 80
	for _, v := range []view{viewDiag, viewHelp} {
		m.setView(v)
		m.key(ke(kDown))
		m.key(ke(kRight))
		m.key(ke(kEnter))
		if got := collect(); len(got) != 0 {
			t.Errorf("%s: arrows sent %v", viewNames[v], wire(got))
		}
		if m.diagScroll == 0 || st.Snap().Vol != 44 {
			t.Errorf("%s: scroll %d vol %d", viewNames[v], m.diagScroll, st.Snap().Vol)
		}
		m.key(ke(kUp))
		m.key(ke(kLeft))
		if m.diagScroll != 0 {
			t.Errorf("%s: ↑ ← should scroll back to the top, at %d", viewNames[v], m.diagScroll)
		}
	}
}

// A bracketed paste is dispatched only when it is a few hotkeys and nothing
// else: a pasted Spotify link used to run prev, two sleep-timer steps, the
// equalizer, a skipped track and a quit.
func TestPasteIsOnlyAFewHotkeys(t *testing.T) {
	m, _, collect := makeModel(t)
	for _, s := range []string{"https://open.spotify.com/track/x", "nnnn", "nx", "n\n", "", "ñ"} {
		m.notice = ""
		if _, cmd := m.Update(tea.PasteMsg{Content: s}); cmd != nil {
			t.Errorf("paste %q returned a command", s)
		}
		if got := collect(); len(got) != 0 || m.view != viewPlayer {
			t.Errorf("paste %q sent %v, view %v; want nothing", s, wire(got), m.view)
		}
		if !strings.Contains(m.notice, "paste ignored") {
			t.Errorf("paste %q: notice %q, want it ignored", s, m.notice)
		}
	}
	// up to three hotkeys still work as typed: next, volume up, the equalizer
	m.Update(tea.PasteMsg{Content: "n+e"})
	if got := wire(collect()); !slices.Equal(got, []string{"NXT", "VOL:46"}) || m.view != viewEQ {
		t.Errorf("paste n+e sent %v, view %v; want [NXT VOL:46] and the equalizer", got, m.view)
	}
}

// Every key the TUI binds translates to its kind; an unbound key is kOther.
func TestTranslateKeys(t *testing.T) {
	cases := []struct {
		key  tea.Key
		want keyKind
	}{
		{tea.Key{Code: tea.KeyEnter}, kEnter},
		{tea.Key{Code: tea.KeyEscape}, kEsc},
		{tea.Key{Code: tea.KeyBackspace}, kBackspace},
		{tea.Key{Code: tea.KeyLeft}, kLeft},
		{tea.Key{Code: tea.KeyRight}, kRight},
		{tea.Key{Code: tea.KeyUp}, kUp},
		{tea.Key{Code: tea.KeyDown}, kDown},
		{tea.Key{Code: tea.KeyTab}, kTab},
		{tea.Key{Code: tea.KeyTab, Mod: tea.ModShift}, kBackTab}, // v2: shift+tab is KeyTab + ModShift
		{tea.Key{Code: tea.KeySpace, Text: " "}, kRune},
		{tea.Key{Code: 'a', Mod: tea.ModCtrl}, kCtrl}, // a chord, never text
		{tea.Key{Code: 'a', Mod: tea.ModAlt}, kOther}, // modified rune: unmapped
	}
	for _, c := range cases {
		if got := translate(c.key); got.kind != c.want {
			t.Errorf("translate(%v).kind = %d, want %d", c.key, got.kind, c.want)
		}
	}
	if ev := translate(tea.Key{Code: tea.KeySpace, Text: " "}); ev.r != ' ' {
		t.Errorf("space rune = %q, want space", ev.r)
	}
	// a printable key carries its rune in Text
	if ev := translate(tea.Key{Code: 'm', Text: "m"}); ev.kind != kRune || ev.r != 'm' {
		t.Errorf("single rune = %+v", ev)
	}
}

// Under the Kitty keyboard protocol a shifted printable arrives as its BASE
// code + ModShift with the shifted character in Text ('?' = '/'+shift), and
// CapsLock rides as a modifier bit on ordinary letters. Those are text input —
// '?', '+', '_', 'Q' must keep working when the terminal upgrades the wire
// encoding (ultraviolet's own MatchString masks exactly Shift|CapsLock).
func TestTranslateKittyShiftedPrintables(t *testing.T) {
	cases := []struct {
		key  tea.Key
		want rune
	}{
		{tea.Key{Code: '/', Text: "?", Mod: tea.ModShift}, '?'},
		{tea.Key{Code: '=', Text: "+", Mod: tea.ModShift}, '+'},
		{tea.Key{Code: '-', Text: "_", Mod: tea.ModShift}, '_'},
		{tea.Key{Code: 'q', Text: "Q", Mod: tea.ModShift}, 'Q'},
		{tea.Key{Code: 'q', Text: "Q", Mod: tea.ModCapsLock}, 'Q'},
		{tea.Key{Code: 's', Text: "S", Mod: tea.ModShift}, 'S'},
		{tea.Key{Code: 'm', Text: "m"}, 'm'}, // plain, for symmetry
	}
	for _, c := range cases {
		if ev := translate(c.key); ev.kind != kRune || ev.r != c.want {
			t.Errorf("translate(%+v) = %+v, want rune %q", c.key, ev, c.want)
		}
	}
	// ctrl/alt-modified printables are chords, never text
	if ev := translate(tea.Key{Code: 'q', Text: "q", Mod: tea.ModCtrl}); ev.kind != kCtrl {
		t.Errorf("ctrl+q = %+v, want kCtrl", ev)
	}
	for _, k := range []tea.Key{
		{Code: 'q', Text: "q", Mod: tea.ModAlt},
		{Code: 'q', Text: "q", Mod: tea.ModShift | tea.ModCtrl},
	} {
		if ev := translate(k); ev.kind != kOther {
			t.Errorf("translate(%+v) = %+v, want kOther", k, ev)
		}
	}
	// shifted multi-rune text still expands via translateAll
	if evs := translateAll(tea.KeyPressMsg{Code: '=', Text: "++", Mod: tea.ModShift}); len(evs) != 2 || evs[1].r != '+' {
		t.Errorf("shifted multi-rune = %+v", evs)
	}
}

// The playback letters reach the device as their codes; an unbound letter is
// inert; Q backs out of a view before it quits.
func TestPlaybackRuneKeys(t *testing.T) {
	m, _, collect := makeModel(t)
	for _, r := range " np=+-_" {
		m.key(kr(r))
	}
	if got := wire(collect()); !slices.Equal(got, []string{"POP", "NXT", "PRE", "VOL:46", "VOL:48", "VOL:46", "VOL:44"}) {
		t.Errorf("space n p = + - _ sent %v", got)
	}
	// e opens the equalizer
	m.key(kr('e'))
	if m.view != viewEQ {
		t.Error("e should open the equalizer")
	}
	// an unmapped rune is a no-op
	if m.key(kr('z')) {
		t.Error("an unmapped rune should not quit")
	}
	// Q backs out of a view first, then quits from the player
	if m.key(kr('Q')) || m.view != viewPlayer {
		t.Error("Q in a view should return to the player, not quit")
	}
	if !m.key(kr('Q')) {
		t.Error("Q should quit")
	}
	if got := collect(); len(got) != 0 {
		t.Errorf("view keys sent %v", wire(got))
	}
}
