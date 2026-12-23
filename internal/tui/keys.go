// Keyboard input: normalization of Bubble Tea key messages and the pane-aware
// dispatch of each keypress.

package tui

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/lucasdaddiego/lp10/internal/workers"
)

// keyKind is the normalized key class dispatched to the controller logic.
type keyKind int

const (
	kOther keyKind = iota
	kEnter
	kEsc
	kLeft
	kRight
	kUp
	kDown
	kTab     // the next numbered view
	kBackTab // shift+tab: the one before
	kBackspace
	kCtrl // ctrl and a letter, in r
	kRune
)

type keyEvent struct {
	kind keyKind
	r    rune
}

// translate normalizes one key press: special keys dispatch on Key.Code
// (shift+tab arrives as KeyTab + ModShift under bubbletea v2), printable keys
// carry their character in Key.Text.
func translate(k tea.Key) keyEvent {
	if k.Mod == tea.ModCtrl && k.Code >= 'a' && k.Code <= 'z' {
		return keyEvent{kind: kCtrl, r: k.Code}
	}
	switch k.Code {
	case tea.KeyEnter:
		return keyEvent{kind: kEnter}
	case tea.KeyEscape:
		return keyEvent{kind: kEsc}
	case tea.KeyLeft:
		return keyEvent{kind: kLeft}
	case tea.KeyRight:
		return keyEvent{kind: kRight}
	case tea.KeyUp:
		return keyEvent{kind: kUp}
	case tea.KeyDown:
		return keyEvent{kind: kDown}
	case tea.KeyTab:
		if k.Mod&tea.ModShift != 0 {
			return keyEvent{kind: kBackTab}
		}
		return keyEvent{kind: kTab}
	case tea.KeyBackspace:
		return keyEvent{kind: kBackspace}
	case tea.KeySpace:
		return keyEvent{kind: kRune, r: ' '}
	}
	if isText(k) {
		if rs := []rune(k.Text); len(rs) == 1 {
			return keyEvent{kind: kRune, r: rs[0]}
		}
	}
	return keyEvent{kind: kOther}
}

// isText reports whether a key press is printable input. Shift and CapsLock
// must NOT disqualify it: under the Kitty keyboard protocol (Ghostty) a '?' or
// '+' arrives as its base code PLUS ModShift with the shifted character in
// Text — masking only the text-compatible modifiers here mirrors ultraviolet's
// own Key.MatchString semantics, so '?', '+', '_' and 'Q' keep working when the
// terminal upgrades the wire encoding. (Legacy encodings send Mod == 0.)
func isText(k tea.Key) bool {
	return k.Text != "" && k.Mod&^(tea.ModShift|tea.ModCapsLock) == 0
}

// translateAll expands one key message into the events to dispatch. A press
// normally carries a single printable rune, but Key.Text may carry several
// (legacy fast-typing/IME paths coalesce); each must be dispatched in order or
// the whole batch is silently lost. A bracketed paste arrives separately as
// tea.PasteMsg — Update feeds its text through pasteEvents.
func translateAll(msg tea.KeyPressMsg) []keyEvent {
	k := tea.Key(msg)
	if isText(k) && len(k.Text) > 1 {
		return runeEvents(k.Text)
	}
	return []keyEvent{translate(k)}
}

// runeEvents turns a run of printable text into one rune-key event per
// character: scripted input (`tmux send-keys`) arrives as key presses and
// drives the hotkeys exactly like typed input.
func runeEvents(s string) []keyEvent {
	rs := []rune(s)
	evs := make([]keyEvent, len(rs))
	for i, r := range rs {
		evs[i] = keyEvent{kind: kRune, r: r}
	}
	return evs
}

// pasteMax is the longest bracketed paste dispatched as hotkeys.
const pasteMax = 3

// hotkeys are the characters the views act on as a bare key (viewKey,
// playbackKey, key's q, the system view's u, l).
const hotkeys = "1234/?iIeEqQ np+=-_msSuUlL"

// pasteEvents is what a bracketed paste stands for: one rune event per
// character when every one is a hotkey and there are at most pasteMax, else
// nothing. A pasted Spotify link used to run its letters as hotkeys — prev,
// two sleep-timer steps, the equalizer, a skipped track and a quit.
func pasteEvents(s string) []keyEvent {
	rs := []rune(s)
	if len(rs) == 0 || len(rs) > pasteMax {
		return nil
	}
	for _, r := range rs {
		if !strings.ContainsRune(hotkeys, r) {
			return nil
		}
	}
	return runeEvents(s)
}

// key dispatches one key event. The search view goes first: there a letter is
// text, not a hotkey. Elsewhere the tabs are global — 1-4 and tab
// switch views, esc (and q, off the player) return to the player, ? toggles
// the help page, and the letters e / i still open (and close) their view —
// then the current view takes what is left. Playback keys work from
// every view that does not claim the letter, so a track can be paused from
// the system view without leaving them.
func (m *model) key(ev keyEvent) (quit bool) {
	if m.miniMode() {
		m.view = viewPlayer // only the player is drawn at mini size
	}
	if m.view == viewSearch && m.searchKey(ev) {
		return false
	}
	if m.viewKey(ev) {
		return false
	}
	if ev.kind == kRune && (ev.r == 'q' || ev.r == 'Q') {
		if m.view != viewPlayer {
			m.view = viewPlayer // q backs out first; a second q quits
			return false
		}
		return true
	}
	switch m.view {
	case viewEQ:
		if m.eqKey(ev) {
			return false
		}
	case viewDiag:
		if m.scrollKey(ev) {
			return false
		}
		if ev.kind == kRune && (ev.r == 'u' || ev.r == 'U') {
			m.updateCheck()
			return false
		}
	case viewHelp:
		// A reference page: esc, q or ? leave it, the arrows scroll it, and
		// the playback keys below work here as the page says they do.
		if m.scrollKey(ev) {
			return false
		}
	default:
		if m.playerKey(ev) {
			return false
		}
	}
	m.playbackKey(ev)
	return false
}

// viewKey handles the keys that move between views. It reports whether the
// event was one of them.
func (m *model) viewKey(ev keyEvent) bool {
	switch ev.kind {
	case kTab, kBackTab:
		// tab cycles the numbered views and shift+tab goes the other way;
		// help is not in the loop, so from there either one steps into it
		if !m.miniMode() {
			next := (m.view + 1) % numberedViews
			if ev.kind == kBackTab {
				next = (m.view + numberedViews - 1) % numberedViews
			}
			if m.view >= numberedViews { // help: tab opens the first view, shift+tab the last
				next = viewPlayer
				if ev.kind == kBackTab {
					next = numberedViews - 1
				}
			}
			m.setView(next)
		}
		return true
	case kEsc:
		if m.view == viewPlayer {
			m.now.pickURI = ""
		}
		m.view = viewPlayer
		return true
	case kRune:
		switch ev.r {
		case '1', '2', '3', '4':
			m.setView(view(ev.r - '1'))
			return true
		case '/':
			m.setView(viewSearch)
			return true
		case '?':
			m.toggleView(viewHelp)
			return true
		case 'l', 'L':
			m.spotifyLogin()
			return true
		case 'i', 'I':
			m.toggleView(viewDiag)
			return true
		case 'e', 'E':
			m.toggleView(viewEQ)
			return true
		}
	}
	return false
}

// setView shows a view. Nothing but the player is drawn at mini size, so the
// switch is refused there. The system view and the help page scroll by one
// shared offset (diagWindow), so a change of view puts it back to the top:
// each opens at its first row, never at the other's position.
func (m *model) setView(v view) {
	if m.miniMode() {
		return
	}
	if v != m.view {
		m.diagScroll = 0
	}
	m.view = v
}

// toggleView shows a view, or returns to the player when it is the one on
// show — so the key that opened a view also closes it.
func (m *model) toggleView(v view) {
	if m.view == v {
		m.view = viewPlayer
		return
	}
	m.setView(v)
}

// scrollKey scrolls the system view or the help page when either is taller
// than the frame: ↑↓ by a row, ←→ by a page. The render clamps the offset, so
// scrolling past either end is inert.
func (m *model) scrollKey(ev keyEvent) bool {
	switch ev.kind {
	case kUp:
		m.diagScrollBy(-1)
	case kDown:
		m.diagScrollBy(+1)
	case kLeft:
		m.diagScrollBy(-m.diagPage())
	case kRight:
		m.diagScrollBy(+m.diagPage())
	default:
		return false
	}
	return true
}

// updateCheck is u in the system view: it asks the vendor's manifest directly
// — a request that leaves the LAN for the vendor's server (the others that
// leave it go to Spotify, after a login), so it is a deliberate keystroke,
// never a side effect of opening the view. LP10_OTA_URL set empty switches the check off and its worker
// never starts, so a raised request would leave the update line on
// "checking…" for the rest of the run: the notice says the check is off
// instead.
func (m *model) updateCheck() {
	if _, on := workers.ManifestURL(); !on {
		m.notify("update check is off · LP10_OTA_URL is empty", noticeFor)
		return
	}
	m.st.RequestOTA()
}

// playerKey is the player's own keys: ↑↓ pick a song from what is up next and
// enter skips to it, ←→ the place in the song. With no song picked enter is
// the same as space.
func (m *model) playerKey(ev keyEvent) bool {
	switch ev.kind {
	case kUp:
		m.movePick(-1)
	case kDown:
		m.movePick(+1)
	case kLeft:
		m.seek(-seekStep)
	case kRight:
		m.seek(+seekStep)
	case kEnter:
		if m.now.pickURI != "" && m.nextShown > 0 {
			m.jump()
		} else {
			m.do("toggle")
		}
	default:
		return false
	}
	return true
}

// eqKey drives the equalizer: ↑↓ select a control, ←→ adjust it, enter
// toggles a switch or steps a preset.
func (m *model) eqKey(ev keyEvent) bool {
	switch ev.kind {
	case kUp:
		m.eqFocus = (m.eqFocus - 1 + len(eqOrder)) % len(eqOrder)
	case kDown:
		m.eqFocus = (m.eqFocus + 1) % len(eqOrder)
	case kLeft:
		m.eqAdjust(-1)
	case kRight:
		m.eqAdjust(+1)
	case kEnter:
		m.eqToggleFocused()
	default:
		return false
	}
	return true
}

// playbackKey is the transport and the timers — available from every view
// that has not claimed the letter.
func (m *model) playbackKey(ev keyEvent) {
	if ev.kind != kRune {
		return
	}
	switch ev.r {
	case ' ':
		m.do("toggle")
	case 'n':
		m.do("next")
	case 'p':
		m.do("prev")
	case '+', '=':
		m.do("volup")
	case '-', '_':
		m.do("voldn")
	case 'm':
		m.do("mute")
	case 's':
		m.sleepCycle(time.Now()) // off -> 15 -> 30 -> 45 -> 60 -> 90 min -> off
		m.notify(m.sleepNotice(), noticeFor)
	case 'S':
		m.sleepCancel()
		m.notify("sleep timer cancelled", noticeFor)
	}
}

// sleepNotice words the sleep timer's state for the notice line.
func (m *model) sleepNotice() string {
	if lbl, _ := m.sleepLabel(time.Now()); lbl != "" {
		return "sleep timer set · " + lbl
	}
	return "sleep timer off"
}
