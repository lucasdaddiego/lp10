package tui

import (
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// A mediaKeyMsg must run the mapped action through do() on the update loop:
// each transport key reaches the tunnel as its own code.
func TestMediaKeyMsgRunsAction(t *testing.T) {
	m, _, collect := makeModel(t)
	for action, want := range map[string]string{"next": "NXT", "prev": "PRE", "toggle": "POP"} {
		m.Update(mediaKeyMsg{action: action})
		if got := wire(collect()); !slices.Equal(got, []string{want}) {
			t.Errorf("media %s -> %v, want [%s]", action, got, want)
		}
	}
}

// The tap re-arming mid-session (Accessibility granted) is good news: "media
// keys on" prints on the notice line in the plain pen, and the red error line
// stays clear.
func TestMediaKeysOnIsANoticeNotAnError(t *testing.T) {
	m, st, _ := makeModel(t)
	var sent []tea.Msg
	mediaKeyConfig(st, func(msg tea.Msg) { sent = append(sent, msg) }).OnActive()
	for _, msg := range sent {
		m.Update(msg)
	}
	if e := st.Snap().Error; e != "" {
		t.Errorf("the error slot holds %q", e)
	}
	if m.notice != "media keys on" || m.noticeWarn {
		t.Errorf("notice %q (warn %v), want \"media keys on\" in the plain pen", m.notice, m.noticeWarn)
	}
}

// LP10_MEDIAKEYS set empty switches the tap off; unset or any value keeps it.
func TestMediaKeysSwitch(t *testing.T) {
	if !mediaKeysWanted() {
		t.Error("unset: the tap should be on")
	}
	t.Setenv(mediaKeysEnv, "")
	if mediaKeysWanted() {
		t.Error("set empty: the tap should be off")
	}
	t.Setenv(mediaKeysEnv, "1")
	if !mediaKeysWanted() {
		t.Error("set to a value: the tap should be on")
	}
}
