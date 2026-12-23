package tui

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// ---- sleep timer: arming ------------------------------------------------------

func TestSleepCyclesPresetsThenOff(t *testing.T) {
	m, _, _ := makeModel(t)
	now := time.Date(2026, 8, 22, 23, 0, 0, 0, time.UTC)
	for i, mins := range sleepPresets {
		m.sleepCycle(now)
		if want := now.Add(time.Duration(mins) * time.Minute); !m.sleepAt.Equal(want) {
			t.Errorf("press %d: sleepAt = %v, want %v", i+1, m.sleepAt, want)
		}
		if lbl, final := m.sleepLabel(now); lbl != GL["sleep"]+" "+strconv.Itoa(mins)+"m" || final {
			t.Errorf("press %d: label = %q final=%v", i+1, lbl, final)
		}
	}
	m.sleepCycle(now) // one past the last preset wraps to off
	if !m.sleepAt.IsZero() {
		t.Errorf("after the last preset the timer should be off, got %v", m.sleepAt)
	}
	if lbl, _ := m.sleepLabel(now); lbl != "" {
		t.Errorf("off label = %q, want empty", lbl)
	}
	m.sleepCycle(now) // and the next press starts over at the first preset
	if want := now.Add(time.Duration(sleepPresets[0]) * time.Minute); !m.sleepAt.Equal(want) {
		t.Errorf("restart: sleepAt = %v, want %v", m.sleepAt, want)
	}
}

// A re-arm restarts the countdown from now: "s" again after ten minutes is a
// fresh 30, not 30 minus the elapsed 10.
func TestSleepRearmRestartsFromNow(t *testing.T) {
	m, _, _ := makeModel(t)
	t0 := time.Date(2026, 8, 22, 23, 0, 0, 0, time.UTC)
	m.sleepCycle(t0)
	t1 := t0.Add(10 * time.Minute)
	m.sleepCycle(t1)
	if want := t1.Add(time.Duration(sleepPresets[1]) * time.Minute); !m.sleepAt.Equal(want) {
		t.Errorf("sleepAt = %v, want %v", m.sleepAt, want)
	}
}

func TestSleepKeysArmAndCancel(t *testing.T) {
	m, _, collect := makeModel(t)
	m.key(kr('s'))
	if m.sleepAt.IsZero() {
		t.Fatal("s should arm the timer")
	}
	if want := "sleep timer set · " + GL["sleep"] + " 15m"; m.notice != want {
		t.Errorf("notice = %q, want %q", m.notice, want)
	}
	if got := collect(); len(got) != 0 {
		t.Errorf("arming must send nothing to the device, sent %v", wire(got))
	}
	m.key(kr('S'))
	if !m.sleepAt.IsZero() || m.notice != "sleep timer cancelled" {
		t.Errorf("S should cancel the timer: at=%v notice=%q", m.sleepAt, m.notice)
	}
	// S with nothing armed is inert
	m.key(kr('S'))
	if !m.sleepAt.IsZero() || m.sleepPreset != 0 {
		t.Error("S on an idle timer should stay off")
	}
	// the keys work from the other views too (global rune keys)
	for _, v := range []view{viewEQ, viewDiag, viewHelp} {
		m.sleepCancel()
		m.setView(v)
		m.key(kr('s'))
		if m.sleepAt.IsZero() {
			t.Errorf("s should arm from the %s view", viewNames[v])
		}
	}
	// stepping past the last preset says it is off
	m.sleepCancel()
	for range len(sleepPresets) + 1 {
		m.key(kr('s'))
	}
	if !m.sleepAt.IsZero() || m.notice != "sleep timer off" {
		t.Errorf("past the last preset: at=%v notice=%q", m.sleepAt, m.notice)
	}
}

// ---- sleep timer: firing ------------------------------------------------------

// At the deadline the timer pauses once — a POP, since that is the device's
// play/pause — flips the screen at once and disarms.
func TestSleepFiresPauseOnceWhilePlaying(t *testing.T) {
	m, st, collect := makeModel(t)
	m.sleepAt = time.Now().Add(-time.Second) // deadline already passed
	m.dispatch(logicMsg{})
	if got := wire(collect()); !slices.Equal(got, []string{"POP"}) {
		t.Fatalf("sent %v, want [POP]", got)
	}
	s := st.Snap()
	if s.Playing {
		t.Error("playing should optimistically flip to paused")
	}
	if s.Error != "" {
		t.Errorf("firing must not post a note (it renders as the red error line), got %q", s.Error)
	}
	if !m.sleepAt.IsZero() {
		t.Error("the timer must disarm after firing")
	}
	// one-shot: the next tick sends nothing (and never a second POP that would resume)
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Errorf("second tick sent %v, want nothing", wire(got))
	}
}

func TestSleepDoesNotFireBeforeDeadline(t *testing.T) {
	m, st, collect := makeModel(t)
	m.sleepAt = time.Now().Add(time.Hour)
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Errorf("sent %v before the deadline", wire(got))
	}
	if m.sleepAt.IsZero() || !st.Snap().Playing {
		t.Error("an unexpired timer must stay armed and leave playback alone")
	}
}

// POP is a toggle: already paused (or idle) at the deadline, the timer must
// disarm quietly — a POP there would RESUME the room.
func TestSleepNeverResumes(t *testing.T) {
	m, st, collect := makeModel(t)
	st.ApplyPlaying(false) // the device paused
	m.sleepAt = time.Now().Add(-time.Second)
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Errorf("paused at the deadline: sent %v, want nothing", wire(got))
	}
	if !m.sleepAt.IsZero() || st.Snap().Playing {
		t.Error("the timer should disarm and leave the pause alone")
	}

	// idle (connected, no track) at the deadline
	m2, _, collect2 := modelWith(idleState())
	m2.sleepAt = time.Now().Add(-time.Second)
	m2.dispatch(logicMsg{})
	if got := collect2(); len(got) != 0 {
		t.Errorf("idle at the deadline: sent %v, want nothing", wire(got))
	}
	if !m2.sleepAt.IsZero() {
		t.Error("an idle deadline should disarm")
	}
}

// ---- sleep timer: label + rendering ------------------------------------------

func TestSleepLabelRoundsUpAndFlagsFinalMinute(t *testing.T) {
	m, _, _ := makeModel(t)
	now := time.Date(2026, 8, 22, 23, 0, 0, 0, time.UTC)
	cases := []struct {
		left  time.Duration
		want  string
		final bool
	}{
		{29*time.Minute + 59*time.Second, "30m", false}, // rounds up, never reads a minute early
		{60 * time.Second, "1m", false},
		{59 * time.Second, "59s", true},
		{1500 * time.Millisecond, "2s", true},
		{-5 * time.Second, "0s", true}, // past due (fires on the next tick) still renders sanely
	}
	for _, c := range cases {
		m.sleepAt = now.Add(c.left)
		lbl, final := m.sleepLabel(now)
		if lbl != GL["sleep"]+" "+c.want || final != c.final {
			t.Errorf("left=%v: label=%q final=%v, want %q/%v", c.left, lbl, final, c.want, c.final)
		}
	}
}

func TestSleepShowsInHeaderAndKeepsWidth(t *testing.T) {
	m, st, _ := makeModel(t)
	now := time.Now()
	const W = 66
	base := stripANSI(m.headerRow(st.Snap(), now, W))
	if strings.Contains(base, GL["sleep"]) {
		t.Fatalf("no timer armed but the header shows one: %q", base)
	}
	m.sleepAt = now.Add(30 * time.Minute)
	styled := m.headerRow(st.Snap(), now, W)
	plain := stripANSI(styled)
	if !strings.Contains(plain, GL["sleep"]+" 30m") {
		t.Errorf("header %q lacks the countdown", plain)
	}
	if got := visWidth(styled); got != W {
		t.Errorf("header width = %d, want exactly %d", got, W)
	}

	// the final minute switches the countdown to the warn pen
	m.sleepAt = now.Add(30 * time.Second)
	final := m.headerRow(st.Snap(), now, W)
	if !strings.Contains(stripANSI(final), GL["sleep"]+" 30s") || !strings.Contains(final, m.sty.pens().warn.render(GL["sleep"]+" 30s")) {
		t.Errorf("final-minute header = %q, want the countdown in the warn pen", stripANSI(final))
	}
	// disconnected: rides after the reconnecting status without breaking width
	m.sleepAt = now.Add(30 * time.Minute)
	st.Disconnect()
	styled = m.headerRow(st.Snap(), now, W)
	if plain := stripANSI(styled); !strings.Contains(plain, "connecting") || !strings.Contains(plain, GL["sleep"]) {
		t.Errorf("disconnected header = %q, want status + countdown", plain)
	}
	if got := visWidth(styled); got != W {
		t.Errorf("disconnected header width = %d, want %d", got, W)
	}
}

// The countdown reaches every face of the player: the mini line, and
// the header over the idle clock.
func TestSleepShowsOnMiniLineAndIdleScreen(t *testing.T) {
	m, st, _ := makeModel(t)
	m.rows, m.cols = MiniRows-1, 120
	m.sleepAt = time.Now().Add(45 * time.Minute)
	if got := stripANSI(render(t, m)); !strings.Contains(got, GL["sleep"]+" 45m") {
		t.Errorf("mini line = %q, want the countdown", got)
	}
	m.sleepCancel()
	if got := stripANSI(m.renderMini(st.Snap(), time.Now())); strings.Contains(got, GL["sleep"]) {
		t.Errorf("mini line = %q, timer off but still shown", got)
	}
	mi, _, _ := modelWith(idleState())
	mi.rows, mi.cols = 40, 120
	mi.sleepAt = time.Now().Add(45 * time.Minute)
	out := clean(render(t, mi))
	if n := strings.Count(out, GL["sleep"]+" 45m"); n != 1 {
		t.Errorf("idle screen shows the countdown %d times, want it in the header:\n%s", n, out)
	}
}

// With the tunnel down at the deadline the timer stays armed: a POP queued
// into a dead link would expire unheard while the room plays on. It fires as
// soon as the link is back.
func TestSleepWaitsForTheLinkThenFires(t *testing.T) {
	m, st, collect := makeModel(t)
	st.Disconnect()
	m.sleepAt = time.Now().Add(-time.Second)
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Fatalf("fired into a dead link: sent %v", wire(got))
	}
	if m.sleepAt.IsZero() {
		t.Fatal("the timer must stay armed while the link is down")
	}
	connect(st) // the link is back, still playing
	st.ApplyStatus("NET", false, 44, true)
	m.dispatch(logicMsg{})
	if got := wire(collect()); !slices.Equal(got, []string{"POP"}) {
		t.Fatalf("after reconnect sent %v, want [POP]", got)
	}
	if !m.sleepAt.IsZero() {
		t.Error("the timer must disarm once it has fired")
	}
}

// The timer that ran out during an outage fires on the reconnect only on a
// play state the new link reported. Until then State holds the one from
// before the outage, and any recognised frame marks the link live: a track
// push in the read that carried the seed's STA reply drops that STA (the
// reader's track-read guard), so the tick sees Connected with the stale
// "playing". If the room was paused meanwhile (the phone, the box's button),
// a POP then is a toggle that resumes it.
func TestSleepWaitsForAPlayStateOnTheNewLink(t *testing.T) {
	m, st, collect := makeModel(t)
	st.Disconnect()
	m.sleepAt = time.Now().Add(-time.Second)
	m.dispatch(logicMsg{})
	connect(st) // a frame marks the link live; no play state on it yet
	st.ApplyTrackField(protocol.FieldTitle, "Persiana Americana")
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Fatalf("fired on the play state from before the outage: sent %v", wire(got))
	}
	if m.sleepAt.IsZero() {
		t.Fatal("the timer must stay armed until the new link reports a play state")
	}
	st.ApplyStatus("NET", false, 44, false) // the room was paused during the outage
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 || !m.sleepAt.IsZero() || st.Snap().Playing {
		t.Errorf("paused room: sent %v, armed %v, playing %v; want nothing sent, disarmed", wire(got), !m.sleepAt.IsZero(), st.Snap().Playing)
	}
}

// The device paused on its own between the tick's snapshot and the fire: the
// decision is State's, under its lock, so the stale snapshot cannot turn the
// timer's POP into a resume.
func TestSleepFireDecidesUnderTheLock(t *testing.T) {
	m, st, collect := makeModel(t)
	snap := st.Snap() // playing, as the tick saw it
	st.ApplyPlaying(false)
	m.sleepAt = time.Now().Add(-time.Second)
	m.sleepFire(time.Now(), snap)
	if got := collect(); len(got) != 0 {
		t.Errorf("a pause that landed after the snapshot still sent %v", wire(got))
	}
	if st.Snap().Playing {
		t.Error("the timer resumed a paused room")
	}
}

// A deadline the link kept from firing that ran out long before the link came
// back (an outage through the night) no longer pauses the morning's playback
// on reconnect: the timer is cancelled with a notice. A short blip still ends
// in the pause.
func TestSleepTooLateOnReconnectIsCancelled(t *testing.T) {
	m, st, collect := makeModel(t)
	m.key(kr('s'))
	collect()
	st.Disconnect()
	m.sleepAt = time.Now().Add(-8 * time.Hour) // it ran out overnight, the link still down
	m.dispatch(logicMsg{})
	if got := collect(); len(got) != 0 {
		t.Fatalf("sent %v while the link was down", wire(got))
	}
	connect(st) // morning: the link is back and music plays
	m.dispatch(logicMsg{})
	if got := wire(collect()); slices.Contains(got, "POP") {
		t.Errorf("the overnight timer paused the morning's playback: %v", got)
	}
	if !m.sleepAt.IsZero() || !st.Snap().Playing {
		t.Errorf("after the reconnect: timer %v, playing %v", m.sleepAt, st.Snap().Playing)
	}
	if want := "sleep timer cancelled · it ran out 8h ago"; m.notice != want {
		t.Errorf("notice = %q, want %q", m.notice, want)
	}

	// nine minutes late (a blip): it still pauses
	m.key(kr('s'))
	st.Disconnect()
	m.sleepAt = time.Now().Add(-9 * time.Minute)
	m.dispatch(logicMsg{})
	connect(st)
	st.ApplyStatus("NET", false, 44, true) // the new link's seed: still playing
	m.dispatch(logicMsg{})
	if got := wire(collect()); !slices.Equal(got, []string{"POP"}) {
		t.Errorf("a blip past the deadline sent %v, want [POP]", got)
	}
	if st.Snap().Playing {
		t.Error("the late-but-close timer should pause")
	}
}

// The timer goes by the clock on the wall. On macOS the monotonic clock
// stands still while the machine sleeps, and Go compares two times by it when
// both carry its reading: a timer armed before the lid closed for the night
// would count on from where it was in the morning, and pause the room then.
// The deadline carries no such reading, so every comparison falls to the wall
// clock, where that night reads as hours late and the timer is cancelled.
func TestSleepGoesByTheWallClock(t *testing.T) {
	m, st, collect := makeModel(t)
	m.key(kr('s')) // armed from time.Now(), monotonic reading and all
	collect()
	if strings.Contains(m.sleepAt.String(), " m=") {
		t.Fatalf("the deadline carries a monotonic reading: %v", m.sleepAt)
	}
	// The morning after, as the wall clock has it (the monotonic clock of a
	// machine that slept through the night would say a few minutes).
	morning := time.Now().Round(0).Add(8 * time.Hour)
	if lbl, final := m.sleepLabel(morning); lbl != GL["sleep"]+" 0s" || !final {
		t.Errorf("label in the morning = %q (final %v), want the countdown run out", lbl, final)
	}
	m.sleepFire(morning, st.Snap())
	if got := wire(collect()); len(got) != 0 || !m.sleepAt.IsZero() || !st.Snap().Playing {
		t.Errorf("in the morning: sent %v, armed %v, playing %v; want the timer cancelled and the room left alone",
			got, !m.sleepAt.IsZero(), st.Snap().Playing)
	}
	if !strings.HasPrefix(m.notice, "sleep timer cancelled · it ran out 7h") {
		t.Errorf("notice = %q", m.notice)
	}

	// On time, with times that never had a monotonic reading.
	t0 := time.Date(2026, 8, 22, 23, 0, 0, 0, time.Local)
	m.sleepCycle(t0)
	m.sleepFire(t0.Add(14*time.Minute), st.Snap())
	if got := collect(); len(got) != 0 || m.sleepAt.IsZero() {
		t.Fatalf("a minute early: sent %v, armed %v", wire(got), !m.sleepAt.IsZero())
	}
	m.sleepFire(t0.Add(15*time.Minute+time.Second), st.Snap())
	if got := wire(collect()); !slices.Equal(got, []string{"POP"}) || !m.sleepAt.IsZero() {
		t.Errorf("at the deadline: sent %v, armed %v; want [POP] and disarmed", got, !m.sleepAt.IsZero())
	}
}
