package protocol

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
)

// ---- helpers ----------------------------------------------------------------

// locked runs f with st.mu held, for the white-box reads and rewinds below.
func locked(st *State, f func()) {
	st.mu.Lock()
	defer st.mu.Unlock()
	f()
}

// armedFor checks that a hold armed between before and after ends d later.
func armedFor(t *testing.T, hold, before, after time.Time, d time.Duration) {
	t.Helper()
	if hold.Before(before.Add(d)) || hold.After(after.Add(d)) {
		t.Errorf("hold ends %v after the change, want %v", hold.Sub(before), d)
	}
}

// assertClean fails when s holds a rune printable must have stripped: any
// control, format or separator rune but the ASCII space (a ZWJ is legal only
// between two kept runes, which none of these inputs have).
func assertClean(t *testing.T, what, s string) {
	t.Helper()
	for _, r := range s {
		if r != ' ' && unicode.In(r, unicode.C, unicode.Z) {
			t.Errorf("%s = %+q keeps %U", what, s, r)
		}
	}
}

// ---- the player, as the tunnel reports it -----------------------------------

// A STA reply lands every field at once, and marks the volume and the play
// state as read; the single-field pushes land theirs.
func TestReadingsLandInTheSnapshot(t *testing.T) {
	st := NewState()
	st.ApplyStatus("NET", true, 44, true)
	s := st.Snap()
	if s.Source != "NET" || !s.Muted || s.Vol != 44 || !s.Playing || !s.PlayKnown || !s.VolLive {
		t.Errorf("after STA: %+v, want NET muted 44 playing, both known", s)
	}
	st.ApplyStatus("NET", false, 12, false)
	if s := st.Snap(); s.Muted || s.Vol != 12 || s.Playing {
		t.Errorf("second STA: muted=%v vol=%d playing=%v, want false 12 false", s.Muted, s.Vol, s.Playing)
	}
	st = NewState()
	st.ApplyVolume(43)
	st.ApplyMute(true)
	st.ApplyPlaying(true)
	st.ApplySource("BT")
	if s := st.Snap(); s.Vol != 43 || !s.VolLive || !s.Muted || !s.Playing || !s.PlayKnown || s.Source != "BT" {
		t.Errorf("snapshot = %+v, want vol 43 live, muted, playing known, source BT", s)
	}
}

// The STA volume is raw on the wire (tunnel.ParseFrames never clamps a
// readback), so the State is where it meets the 0..100 invariant: every
// reading and every local set, without an overflow.
func TestVolumeClamps(t *testing.T) {
	for _, c := range []struct{ in, want int }{{44, 44}, {math.MaxInt, 100}, {math.MinInt, 0}} {
		st := NewState()
		st.ApplyStatus("NET", false, c.in, false)
		if got := st.Snap().Vol; got != c.want {
			t.Errorf("ApplyStatus vol %d -> %d, want %d", c.in, got, c.want)
		}
		st = NewState()
		st.ApplyVolume(c.in)
		if got := st.Snap().Vol; got != c.want {
			t.Errorf("ApplyVolume(%d) -> %d, want %d", c.in, got, c.want)
		}
		st = NewState()
		if got := st.SetVol(c.in); got != c.want || st.Snap().Vol != c.want {
			t.Errorf("SetVol(%d) = %d, Vol %d, want %d", c.in, got, st.Snap().Vol, c.want)
		}
	}
}

// An empty source (a STA reply with no first field, or "SRC:") says nothing
// about the input: it must neither blank the source nor drop the track.
func TestEmptySourceKeepsTheCurrentOne(t *testing.T) {
	st := NewState()
	st.ApplySource("NET")
	st.ApplyTrackField(FieldTitle, "Big Bang")
	st.ApplyStatus("", false, 40, true)
	st.ApplySource("")
	st.ApplySource("\x1b\x07") // strips to ""
	s := st.Snap()
	if s.Source != "NET" {
		t.Errorf("source = %q, want NET kept", s.Source)
	}
	if s.Track == nil || s.Track.TrackName != "Big Bang" {
		t.Errorf("track = %+v, want Big Bang kept", s.Track)
	}
}

// A source change drops the track — what NET announced is not what BT plays
// — but the first source of the run (from "") and a repeat of the same one
// keep it. The comparison runs on the stripped value, so an injected control
// byte cannot fake a change.
func TestSourceChangeClearsTheTrack(t *testing.T) {
	cases := []struct {
		name      string
		first     string // "" = no source before the track
		next      string
		via       func(st *State, src string)
		wantTrack bool
	}{
		{"first source keeps", "", "NET", func(st *State, s string) { st.ApplySource(s) }, true},
		{"same after strip keeps", "NET", "N\x1bE\u202eT", func(st *State, s string) { st.ApplySource(s) }, true},
		{"SRC change clears", "NET", "BT", func(st *State, s string) { st.ApplySource(s) }, false},
		{"STA change clears", "NET", "LINE-IN", func(st *State, s string) { st.ApplyStatus(s, false, 30, true) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := NewState()
			if c.first != "" {
				st.ApplySource(c.first)
			}
			st.ApplyTrackField(FieldTitle, "Big Bang")
			c.via(st, c.next)
			s := st.Snap()
			if got := s.Track != nil; got != c.wantTrack {
				t.Errorf("track kept = %v, want %v (track %+v)", got, c.wantTrack, s.Track)
			}
			if want := printable(c.next); s.Source != want {
				t.Errorf("source = %q, want %q", s.Source, want)
			}
		})
	}
}

// ---- echo holds -------------------------------------------------------------

// Every local change arms a hold for its documented duration; inside it the
// device's reading of the same value (a poll answered before the change
// landed) is ignored, and once it ends the device's reading applies again.
// The test rewinds the deadline instead of sleeping through the window.
func TestEchoHolds(t *testing.T) {
	type reading struct {
		name string
		do   func(st *State)
	}
	cases := []struct {
		name     string
		dur      time.Duration
		setup    func(st *State)
		local    func(st *State)
		deadline func(st *State) time.Time // read under st.mu
		expire   func(st *State)           // run under st.mu
		readings []reading
		read     func(st *State) any
		local0   any // the value right after the local change
		device   any // the device's reading, once the hold is over
	}{
		{
			name: "volume", dur: VolHoldDuration,
			local:    func(st *State) { st.SetVol(20) },
			deadline: func(st *State) time.Time { return st.volHold },
			expire:   func(st *State) { st.volHold = time.Now().Add(-time.Millisecond) },
			readings: []reading{
				{"VOL", func(st *State) { st.ApplyVolume(44) }},
				{"STA", func(st *State) { st.ApplyStatus("NET", false, 44, false) }},
			},
			read:   func(st *State) any { return st.Snap().Vol },
			local0: 20, device: 44,
		},
		{
			name: "volume step", dur: VolHoldDuration,
			setup:    func(st *State) { st.ApplyVolume(50) },
			local:    func(st *State) { st.AdjustVol(-10) },
			deadline: func(st *State) time.Time { return st.volHold },
			expire:   func(st *State) { st.volHold = time.Now().Add(-time.Millisecond) },
			readings: []reading{{"VOL", func(st *State) { st.ApplyVolume(50) }}},
			read:     func(st *State) any { return st.Snap().Vol },
			local0:   40, device: 50,
		},
		{
			name: "mute", dur: MuteHoldDuration,
			local:    func(st *State) { st.ToggleMute() },
			deadline: func(st *State) time.Time { return st.muteHold },
			expire:   func(st *State) { st.muteHold = time.Now().Add(-time.Millisecond) },
			readings: []reading{
				{"MUT", func(st *State) { st.ApplyMute(false) }},
				{"STA", func(st *State) { st.ApplyStatus("NET", false, 30, false) }},
			},
			read:   func(st *State) any { return st.Snap().Muted },
			local0: true, device: false,
		},
		{
			name: "play toggle", dur: PlayHoldDuration,
			local:    func(st *State) { st.ToggleOptimistic() },
			deadline: func(st *State) time.Time { return st.playHold },
			expire:   func(st *State) { st.playHold = time.Now().Add(-time.Millisecond) },
			readings: []reading{
				{"PLA", func(st *State) { st.ApplyPlaying(false) }},
				{"STA", func(st *State) { st.ApplyStatus("NET", false, 30, false) }},
			},
			read:   func(st *State) any { return st.Snap().Playing },
			local0: true, device: false,
		},
		{
			name: "pause", dur: PlayHoldDuration,
			setup:    func(st *State) { st.ApplyPlaying(true) },
			local:    func(st *State) { st.PauseOptimistic() },
			deadline: func(st *State) time.Time { return st.playHold },
			expire:   func(st *State) { st.playHold = time.Now().Add(-time.Millisecond) },
			readings: []reading{
				{"PLA", func(st *State) { st.ApplyPlaying(true) }},
				{"STA", func(st *State) { st.ApplyStatus("NET", false, 30, true) }},
			},
			read:   func(st *State) any { return st.Snap().Playing },
			local0: false, device: true,
		},
		{
			name: "EQ control", dur: EQHoldDuration,
			local:    func(st *State) { st.SetEQLocal("BAS", 3) },
			deadline: func(st *State) time.Time { return st.eqHold["BAS"] },
			expire:   func(st *State) { st.eqHold["BAS"] = time.Now().Add(-time.Millisecond) },
			readings: []reading{{"BAS", func(st *State) { st.ApplyTunnel("BAS", -2) }}},
			read: func(st *State) any {
				v, _ := st.EQValue("BAS")
				return v
			},
			local0: 3, device: -2,
		},
	}
	for _, c := range cases {
		for _, r := range c.readings {
			t.Run(c.name+"/"+r.name, func(t *testing.T) {
				st := NewState()
				if c.setup != nil {
					c.setup(st)
				}
				before := time.Now()
				c.local(st)
				after := time.Now()
				locked(st, func() { armedFor(t, c.deadline(st), before, after, c.dur) })
				if got := c.read(st); got != c.local0 {
					t.Fatalf("after the local change: %v, want %v", got, c.local0)
				}
				r.do(st)
				if got := c.read(st); got != c.local0 {
					t.Errorf("inside the hold the device's %s overrode the local change: %v, want %v", r.name, got, c.local0)
				}
				locked(st, func() { c.expire(st) })
				r.do(st)
				if got := c.read(st); got != c.device {
					t.Errorf("after the hold the device's %s was ignored: %v, want %v", r.name, got, c.device)
				}
			})
		}
	}
}

// A held reading still proves the device answered: VolLive and PlayKnown
// turn true even when the value itself is suppressed, so a volume step is
// never computed from a cached level once the device has spoken.
func TestHeldReadingStillMarksLive(t *testing.T) {
	st := NewState()
	st.Preload(30)
	st.SetVol(20)
	st.ToggleOptimistic()
	st.ApplyStatus("NET", false, 44, false)
	s := st.Snap()
	if !s.VolLive || !s.PlayKnown {
		t.Errorf("VolLive=%v PlayKnown=%v, want both true after a held STA", s.VolLive, s.PlayKnown)
	}
	if s.Vol != 20 || !s.Playing {
		t.Errorf("vol=%d playing=%v, want the held 20/true", s.Vol, s.Playing)
	}
}

// The holds are per value: a held mute does not stop the same STA reply from
// applying the volume, the play state and the source.
func TestHoldsAreIndependent(t *testing.T) {
	st := NewState()
	st.ToggleMute() // muted, held
	st.ApplyStatus("BT", false, 31, true)
	s := st.Snap()
	if !s.Muted {
		t.Error("the mute hold was ignored")
	}
	if s.Vol != 31 || !s.Playing || s.Source != "BT" {
		t.Errorf("vol=%d playing=%v source=%q, want 31 true BT (not held)", s.Vol, s.Playing, s.Source)
	}
	// and an EQ hold is per control
	st.SetEQLocal("BAS", 3)
	st.ApplyTunnel("BAS", 0)
	st.ApplyTunnel("TRE", 5)
	if v, _ := st.EQValue("BAS"); v != 3 {
		t.Errorf("BAS = %d, want the held 3", v)
	}
	if v, ok := st.EQValue("TRE"); !ok || v != 5 {
		t.Errorf("TRE = (%d, %v), want (5, true): another control's hold must not block it", v, ok)
	}
}

// ---- the volume bridge ------------------------------------------------------

// expireVolHold ends the local volume hold as if VolHoldDuration had passed.
func expireVolHold(st *State) {
	locked(st, func() { st.volHold = time.Now().Add(-time.Millisecond) })
}

// takeBridge asserts what TakeVolumeBridge hands over, and that it hands it
// over once.
func takeBridge(t *testing.T, st *State, want int, wantOK bool) {
	t.Helper()
	v, ok := st.TakeVolumeBridge()
	if ok != wantOK || (ok && v != want) {
		if wantOK {
			t.Errorf("TakeVolumeBridge = (%d, %v), want (%d, true)", v, ok, want)
		} else {
			t.Errorf("TakeVolumeBridge = (%d, %v), want nothing pending", v, ok)
		}
	}
	if ok {
		if v2, ok2 := st.TakeVolumeBridge(); ok2 {
			t.Errorf("the bridge was handed over twice (second: %d)", v2)
		}
	}
}

// On AR241CP_8747 a level the device reports but lp10 did not set is re-sent
// through the tunnel (see TakeVolumeBridge): the first reading of each
// connection, and every later reading that differs from the last one —
// unless it lands inside lp10's own echo hold.
func TestVolumeBridge(t *testing.T) {
	type step struct {
		do     func(st *State)
		want   int
		wantOK bool
	}
	vol := func(v int) func(st *State) { return func(st *State) { st.ApplyVolume(v) } }
	sta := func(v int) func(st *State) { return func(st *State) { st.ApplyStatus("NET", false, v, true) } }
	cases := []struct {
		name  string
		steps []step
	}{
		{"first VOL bridges", []step{{vol(30), 30, true}}},
		{"first STA bridges", []step{{sta(44), 44, true}}},
		{"same reading again does not", []step{{vol(30), 30, true}, {vol(30), 0, false}, {sta(30), 0, false}}},
		{"a different reading bridges", []step{{vol(30), 30, true}, {vol(35), 35, true}, {sta(20), 20, true}}},
		{"the latest pending wins", []step{{func(st *State) { st.ApplyVolume(30); st.ApplyVolume(31) }, 31, true}}},
		{"clamped", []step{{vol(math.MaxInt), 100, true}, {vol(100), 0, false}, {sta(150), 0, false}, {vol(math.MinInt), 0, true}}},
		{"a preload is not a reading", []step{{func(st *State) { st.Preload(30) }, 0, false}, {vol(30), 30, true}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := NewState()
			for _, s := range c.steps {
				s.do(st)
				takeBridge(t, st, s.want, s.wantOK)
			}
		})
	}
}

// A reading inside the local hold is lp10's own level coming back: it does
// not bridge, but it is still the device's latest level, so the same echo
// after the hold does not bridge either.
func TestVolumeBridgeSkipsTheLocalHold(t *testing.T) {
	st := NewState()
	st.ApplyVolume(30)
	takeBridge(t, st, 30, true)
	st.SetVol(40) // held
	st.ApplyVolume(40)
	takeBridge(t, st, 0, false)
	st.ApplyStatus("NET", false, 40, true)
	takeBridge(t, st, 0, false)
	expireVolHold(st)
	st.ApplyVolume(40)
	takeBridge(t, st, 0, false)
	if got := st.Snap().Vol; got != 40 {
		t.Errorf("Vol = %d, want 40", got)
	}
	// a change made elsewhere after the hold bridges again
	st.ApplyVolume(25)
	takeBridge(t, st, 25, true)
}

// A local set replaces a level still waiting to be bridged: the worker takes
// the bridge after the key's own VOL write, so an older device level sent
// then would undo the step the user just made.
func TestLocalVolumeCancelsAPendingBridge(t *testing.T) {
	st := NewState()
	st.ApplyVolume(30) // pending, not yet taken
	st.SetVol(35)
	takeBridge(t, st, 0, false)
}

// A stale reading inside the hold updates the device's last level too, so the
// level the device settles on after the hold differs from it and bridges —
// a harmless re-send of lp10's own level.
func TestVolumeBridgeAfterAStaleEchoInTheHold(t *testing.T) {
	st := NewState()
	st.ApplyVolume(30)
	takeBridge(t, st, 30, true)
	st.SetVol(40)
	st.ApplyVolume(30) // answered before the set landed
	takeBridge(t, st, 0, false)
	expireVolHold(st)
	st.ApplyVolume(40)
	takeBridge(t, st, 40, true)
}

// A new connection starts the bridge over: the pending level of the old one
// is dropped (it may never have been written), and the first reading of the
// new one bridges even when it repeats the old level.
func TestVolumeBridgeRestartsPerConnection(t *testing.T) {
	st := NewState()
	st.StartConnection()
	st.ApplyVolume(30)
	st.StartConnection()
	takeBridge(t, st, 0, false)
	st.ApplyVolume(30)
	takeBridge(t, st, 30, true)
	st.ApplyVolume(30)
	takeBridge(t, st, 0, false)
	st.Disconnect() // only a new attempt restarts it
	st.ApplyVolume(30)
	takeBridge(t, st, 0, false)
}

// ---- the track --------------------------------------------------------------

func TestApplyTrackField(t *testing.T) {
	st := NewState()
	st.ApplyTrackField(FieldTitle, "Big Bang")
	st.ApplyTrackField(FieldArtist, "Usted Señalemelo")
	st.ApplyTrackField(FieldAlbum, "Big Bang")
	want := Track{TrackName: "Big Bang", Artist: "Usted Señalemelo", Album: "Big Bang"}
	if got := st.Snap().Track; got == nil || *got != want {
		t.Fatalf("track = %+v, want %+v", got, want)
	}
	// a title starts a new track: the last one's artist and album must not
	// linger beside it
	st.ApplyTrackField(FieldTitle, "Otra")
	if got := st.Snap().Track; got == nil || *got != (Track{TrackName: "Otra"}) {
		t.Errorf("after a new TIT: %+v, want only the title", got)
	}
	st.ApplyTrackField(FieldAlbum, "Disco")
	if got := st.Snap().Track; got == nil || *got != (Track{TrackName: "Otra", Album: "Disco"}) {
		t.Errorf("ALB did not fill in the current track: %+v", got)
	}
}

// Should a title ever be missing, an artist or an album still starts a track.
func TestArtistOrAlbumStartsATrack(t *testing.T) {
	for _, field := range []string{FieldArtist, FieldAlbum} {
		st := NewState()
		st.ApplyTrackField(field, "X")
		got := st.Snap().Track
		if got == nil {
			t.Fatalf("%s with no track: still nil", field)
		}
		if (field == FieldArtist && got.Artist != "X") || (field == FieldAlbum && got.Album != "X") || got.TrackName != "" {
			t.Errorf("%s started %+v", field, got)
		}
	}
}

func TestUnknownTrackFieldIgnored(t *testing.T) {
	st := NewState()
	st.ApplyTrackField("XYZ", "junk")
	st.ApplyTrackField("RAW", "NEXT")
	if got := st.Snap().Track; got != nil {
		t.Fatalf("an unknown field started a track: %+v", got)
	}
	st.ApplyTrackField(FieldTitle, "Big Bang")
	before := st.Snap().Track
	st.ApplyTrackField("tit", "lowercase") // codes are case-sensitive
	if after := st.Snap().Track; after != before || *after != (Track{TrackName: "Big Bang"}) {
		t.Errorf("an unknown field changed the track: %+v -> %+v", before, after)
	}
}

// A published *Track is never mutated: the TUI may still be rendering a
// Snapshot taken before the next field arrived, without the lock.
func TestPublishedTrackIsNeverMutated(t *testing.T) {
	st := NewState()
	st.ApplyTrackField(FieldTitle, "Big Bang")
	old := st.Snap()
	st.ApplyTrackField(FieldArtist, "Usted Señalemelo")
	st.ApplyTrackField(FieldAlbum, "Big Bang")
	st.ApplyVendor("spotify")
	st.ApplyTrackField(FieldTitle, "Otra")
	if *old.Track != (Track{TrackName: "Big Bang"}) {
		t.Errorf("an earlier Snapshot's track changed: %+v", *old.Track)
	}
	if st.Snap().Track == old.Track {
		t.Error("the State still publishes the old pointer")
	}
}

func TestApplyVendorNamesTheService(t *testing.T) {
	st := NewState()
	st.ApplyTrackField(FieldTitle, "Big Bang")
	old := st.Snap().Track
	st.ApplyVendor("spotify")
	s := st.Snap()
	if s.Service != "spotify" {
		t.Errorf("Service = %q, want spotify", s.Service)
	}
	if s.Track == nil || s.Track.Service != "spotify" || s.Track.TrackName != "Big Bang" {
		t.Errorf("current track = %+v, want Big Bang on spotify", s.Track)
	}
	if old.Service != "" {
		t.Errorf("ApplyVendor mutated the published track: %+v", old)
	}
	// the same word again republishes nothing
	cur := st.Snap().Track
	st.ApplyVendor("spotify")
	if st.Snap().Track != cur {
		t.Error("an unchanged vendor replaced the track")
	}
	// the next tracks carry it, a title included
	st.ApplyTrackField(FieldTitle, "Otra")
	st.ApplyTrackField(FieldArtist, "Alguien")
	if got := st.Snap().Track; got.Service != "spotify" {
		t.Errorf("next track's service = %q, want spotify", got.Service)
	}
	// a new vendor renames the current one
	st.ApplyVendor("tidal")
	if got := st.Snap().Track; got.Service != "tidal" || got.Artist != "Alguien" {
		t.Errorf("after VND:tidal: %+v", got)
	}
}

// ---- control-stripping at every device-string entry -------------------------

// Every string the device (or the vendor) supplies passes printable on its way
// into State: an ESC, a BEL, a C1 CSI (U+009B) or a bidi override in any of
// them must never reach the terminal, and a line separator reaches it as a
// plain space.
func TestEveryDeviceStringIsStripped(t *testing.T) {
	const hostile = "a\x1b[2J\x07\u009b\u202eb\u2066c\u2028d"
	const want = "a[2Jbc d"
	cases := []struct {
		name  string
		apply func(st *State, s string)
		read  func(st *State) string
	}{
		{"STA source", func(st *State, s string) { st.ApplyStatus(s, false, 1, false) },
			func(st *State) string { return st.Snap().Source }},
		{"SRC", func(st *State, s string) { st.ApplySource(s) },
			func(st *State) string { return st.Snap().Source }},
		{"TIT", func(st *State, s string) { st.ApplyTrackField(FieldTitle, s) },
			func(st *State) string { return st.Snap().Track.TrackName }},
		{"ART", func(st *State, s string) { st.ApplyTrackField(FieldArtist, s) },
			func(st *State) string { return st.Snap().Track.Artist }},
		{"ALB", func(st *State, s string) { st.ApplyTrackField(FieldAlbum, s) },
			func(st *State) string { return st.Snap().Track.Album }},
		{"VND", func(st *State, s string) { st.ApplyVendor(s) },
			func(st *State) string { return st.Snap().Service }},
		{"VND on the track", func(st *State, s string) { st.ApplyTrackField(FieldTitle, "t"); st.ApplyVendor(s) },
			func(st *State) string { return st.Snap().Track.Service }},
		{"VND carried", func(st *State, s string) { st.ApplyVendor(s); st.ApplyTrackField(FieldTitle, "t") },
			func(st *State) string { return st.Snap().Track.Service }},
		{"VER", func(st *State, s string) { st.ApplyVersion(s) },
			func(st *State) string { return st.DiagnosticView().MCU }},
		{"Note", func(st *State, s string) { st.Note(s) },
			func(st *State) string { return st.Snap().Error }},
		{"LSSDP FW", func(st *State, s string) { st.SetLSSDP(&LSSDPInfo{FW: s}) },
			func(st *State) string { return st.DiagnosticView().LSSDP.FW }},
		{"LSSDP State", func(st *State, s string) { st.SetLSSDP(&LSSDPInfo{State: s}) },
			func(st *State) string { return st.DiagnosticView().LSSDP.State }},
		{"LSSDP NetMode", func(st *State, s string) { st.SetLSSDP(&LSSDPInfo{NetMode: s}) },
			func(st *State) string { return st.DiagnosticView().LSSDP.NetMode }},
		{"ZC StatusString", func(st *State, s string) { st.SetSpotifyZC(&SpotifyZC{StatusString: s}, 1) },
			func(st *State) string { return st.DiagnosticView().SpotifyZC.StatusString }},
		{"ZC ActiveUser", func(st *State, s string) { st.SetSpotifyZC(&SpotifyZC{ActiveUser: s}, 1) },
			func(st *State) string { return st.DiagnosticView().SpotifyZC.ActiveUser }},
		{"ZC LibraryVersion", func(st *State, s string) { st.SetSpotifyZC(&SpotifyZC{LibraryVersion: s}, 1) },
			func(st *State) string { return st.DiagnosticView().SpotifyZC.LibraryVersion }},
		{"OTA Asked", func(st *State, s string) { st.SetOTA(OTAInfo{Asked: s}) },
			func(st *State) string { return st.DiagnosticView().OTA.Asked }},
		{"OTA Offered", func(st *State, s string) { st.SetOTA(OTAInfo{Offered: s}) },
			func(st *State) string { return st.DiagnosticView().OTA.Offered }},
		{"OTA Err", func(st *State, s string) { st.SetOTA(OTAInfo{Err: s}) },
			func(st *State) string { return st.DiagnosticView().OTA.Err }},
		{"OTA PackageURL", func(st *State, s string) { st.SetOTA(OTAInfo{PackageURL: s}) },
			func(st *State) string { return st.DiagnosticView().OTA.PackageURL }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := NewState()
			c.apply(st, hostile)
			got := c.read(st)
			if got != want {
				t.Errorf("stored %+q, want %+q", got, want)
			}
			assertClean(t, c.name, got)
		})
	}
}

// ---- optimistic play/pause --------------------------------------------------

func TestToggleOptimistic(t *testing.T) {
	st := NewState()
	if was := st.ToggleOptimistic(); was {
		t.Error("a fresh State reported it WAS playing")
	}
	if !st.Snap().Playing {
		t.Error("the toggle did not start playback on screen")
	}
	if was := st.ToggleOptimistic(); !was {
		t.Error("the second toggle reported it was NOT playing")
	}
	if st.Snap().Playing {
		t.Error("the second toggle did not pause on screen")
	}
}

// PauseOptimistic is one-way: a paused player is never "paused" again (that
// would send POP, a toggle, and resume it) and arms no hold. With no play
// state read on this connection it decides nothing and says so.
func TestPauseOptimisticIsOneWay(t *testing.T) {
	st := NewState()
	if pause, known := st.PauseOptimistic(); pause || known {
		t.Fatalf("no play state read: (%v, %v), want (false, false)", pause, known)
	}
	st.ApplyPlaying(false)
	if pause, known := st.PauseOptimistic(); pause || !known {
		t.Fatal("a paused player must not be paused again (POP would resume it)")
	}
	locked(st, func() {
		if !st.playHold.IsZero() {
			t.Error("a refused pause armed the play hold")
		}
	})
	if st.Snap().Playing {
		t.Fatal("a refused pause changed the play state")
	}
	st.ApplyPlaying(true)
	if pause, _ := st.PauseOptimistic(); !pause {
		t.Fatal("a playing player must pause")
	}
	if st.Snap().Playing {
		t.Error("Playing is still true after the pause")
	}
	if pause, _ := st.PauseOptimistic(); pause {
		t.Error("the second call must be a no-op: one-shot, never a resume")
	}
}

// A new connection forgets the play state as a basis for the pause: the
// room may have paused during the outage, and "playing" from before it would
// make the timer's POP a resume.
func TestPauseOptimisticWaitsForTheNewConnection(t *testing.T) {
	st := NewState()
	st.StartConnection()
	st.ApplyStatus("NET", false, 44, true)
	st.Disconnect()
	st.StartConnection()
	st.Received()
	if pause, known := st.PauseOptimistic(); pause || known || !st.Snap().Playing || st.Snap().PlayKnown {
		t.Errorf("before the new link's play state: (%v, %v), snap %+v", pause, known, st.Snap())
	}
	st.ApplyStatus("NET", false, 44, true)
	if pause, known := st.PauseOptimistic(); !pause || !known {
		t.Errorf("after the new link's STA: (%v, %v), want (true, true)", pause, known)
	}
}

// The optimistic flip is the screen's guess, not the device's word: space on
// a box with nothing loaded starts nothing, and once the hold is over and the
// device still says "stopped" the box is idle, not paused.
func TestOptimisticToggleOnAnIdleBoxIsNotAPause(t *testing.T) {
	st := NewState()
	st.ApplyStatus("NET", false, 40, false)
	st.ToggleOptimistic()
	if s := st.Snap(); !s.Playing || s.Paused {
		t.Fatalf("inside the hold: %+v, want the optimistic play", s)
	}
	st.ApplyStatus("NET", false, 40, false) // held: the screen keeps its flip
	locked(st, func() { st.playHold = time.Now().Add(-time.Millisecond) })
	st.ApplyStatus("NET", false, 40, false)
	if s := st.Snap(); s.Playing || s.Paused {
		t.Errorf("the device never started: playing=%v paused=%v, want idle", s.Playing, s.Paused)
	}
	// nor does the sleep timer's pause of that guess leave a pause behind
	st.ToggleOptimistic()
	if pause, known := st.PauseOptimistic(); !pause || !known {
		t.Fatalf("PauseOptimistic = (%v, %v), want (true, true)", pause, known)
	}
	if st.Snap().Paused {
		t.Error("a pause of a start the device never confirmed reads paused")
	}
}

// The play hold guards the play flag, not the fact that the device played: a
// start it reports inside the hold (the answer to the key itself) counts, so
// a pause right after it is a pause — by key or by the sleep timer.
func TestAStartInsideThePlayHoldCountsAsPlayed(t *testing.T) {
	for _, report := range []struct {
		name string
		do   func(st *State)
	}{
		{"PLA", func(st *State) { st.ApplyPlaying(true) }},
		{"STA", func(st *State) { st.ApplyStatus("NET", false, 40, true) }},
	} {
		for _, pause := range []struct {
			name string
			do   func(st *State)
		}{
			{"key", func(st *State) { st.ToggleOptimistic() }},
			{"sleep timer", func(st *State) { st.PauseOptimistic() }},
		} {
			t.Run(report.name+"/"+pause.name, func(t *testing.T) {
				st := NewState()
				st.ApplyStatus("NET", false, 40, false)
				st.ToggleOptimistic() // play: the hold is armed
				report.do(st)         // the device's answer, inside it
				pause.do(st)
				if s := st.Snap(); s.Playing || !s.Paused {
					t.Errorf("playing=%v paused=%v, want paused", s.Playing, s.Paused)
				}
			})
		}
	}
	// a held "stopped" is no start
	st := NewState()
	st.ApplyStatus("NET", false, 40, false)
	st.ToggleOptimistic()
	st.ApplyPlaying(false)
	st.ToggleOptimistic()
	if st.Snap().Paused {
		t.Error("a held PLA:0 counted as having played")
	}
}

// ---- volume / mute ----------------------------------------------------------

// AdjustVol never computes cur+delta when that could overflow: an extreme
// delta from any level lands on the bound, not on a wrapped negative.
func TestAdjustVolGuardsOverflow(t *testing.T) {
	cases := []struct{ cur, delta, want int }{
		{50, 2, 52},
		{50, -4, 46},
		{50, 50, 100}, // exactly to the top
		{50, -50, 0},  // exactly to the bottom
		{100, math.MaxInt, 100},
		{0, math.MinInt, 0},
	}
	for _, c := range cases {
		st := NewState()
		st.SetVol(c.cur)
		if got := st.AdjustVol(c.delta); got != c.want {
			t.Errorf("from %d AdjustVol(%d) = %d, want %d", c.cur, c.delta, got, c.want)
		}
		if got := st.Snap().Vol; got != c.want {
			t.Errorf("from %d AdjustVol(%d): Snap().Vol = %d, want %d", c.cur, c.delta, got, c.want)
		}
	}
}

func TestToggleMute(t *testing.T) {
	st := NewState()
	if !st.ToggleMute() {
		t.Error("the first toggle must return the new state, muted")
	}
	if !st.Snap().Muted {
		t.Error("Snap().Muted is false after muting")
	}
	if st.ToggleMute() {
		t.Error("the second toggle must return unmuted")
	}
	if st.Snap().Muted {
		t.Error("Snap().Muted is true after unmuting")
	}
}

// Preload seeds the cached level for the first paint: clamped, and not live
// — the device has not spoken yet.
func TestPreloadClampsAndIsNotLive(t *testing.T) {
	st := NewState()
	st.Preload(150)
	if s := st.Snap(); s.Vol != 100 || s.VolLive {
		t.Errorf("Preload(150): Vol = %d live=%v, want 100, not live", s.Vol, s.VolLive)
	}
	// it arms no hold: the device's first reading replaces it at once
	st = NewState()
	st.Preload(30)
	st.ApplyVolume(44)
	if got := st.Snap().Vol; got != 44 {
		t.Errorf("the device's reading after a preload: %d, want 44", got)
	}
}

// ---- EQ / tone control state ------------------------------------------------

func TestEQValuesAndPreload(t *testing.T) {
	st := NewState()
	seed := map[string]int{"BAS": 2, "TRE": -1}
	st.PreloadEQ(seed)
	seed["BAS"] = 9 // the caller's map is copied, not kept
	if v, ok := st.EQValue("BAS"); !ok || v != 2 {
		t.Errorf("EQValue(BAS) = (%d, %v), want (2, true)", v, ok)
	}
	// a preload arms no hold: the device's seed overwrites it at once
	st.ApplyTunnel("TRE", 4)
	if v, _ := st.EQValue("TRE"); v != 4 {
		t.Errorf("TRE = %d after the device's reading, want 4", v)
	}
	if v, ok := st.EQValue("MID"); ok {
		t.Errorf("EQValue(MID) = (%d, true), never read", v)
	}
	// a preload merges: a known value it does not name stays
	st.PreloadEQ(map[string]int{"MID": 1})
	if v, _ := st.EQValue("TRE"); v != 4 {
		t.Errorf("PreloadEQ dropped TRE: %d", v)
	}
}

// EQView and EQPresets hand out copies: a caller mutating the result (the TUI
// rendering it) must never change the State the workers write.
func TestEQReadersReturnCopies(t *testing.T) {
	st := NewState()
	st.ApplyTunnel("BAS", 3)
	st.Received()
	connected, vals := st.EQView()
	if !connected || vals["BAS"] != 3 {
		t.Fatalf("EQView = (%v, %v), want (true, BAS:3)", connected, vals)
	}
	vals["BAS"] = 99
	vals["NEW"] = 1
	if v, _ := st.EQValue("BAS"); v != 3 {
		t.Errorf("mutating EQView's map changed BAS to %d", v)
	}
	if _, ok := st.EQValue("NEW"); ok {
		t.Error("mutating EQView's map added a control")
	}

	names := []string{"Flat", "Classical", "Pop"}
	st.SetEQPresets(names)
	names[0] = "Mutated" // the caller's slice is copied, not kept
	got := st.EQPresets()
	if !slices.Equal(got, []string{"Flat", "Classical", "Pop"}) {
		t.Fatalf("EQPresets = %q", got)
	}
	got[1] = "Mutated"
	if again := st.EQPresets(); again[1] != "Classical" {
		t.Errorf("mutating EQPresets' result changed the State: %q", again)
	}
	st.SetEQPresets(nil)
	if st.EQPresets() != nil {
		t.Error("SetEQPresets(nil) left names behind")
	}
}

// ---- connection liveness ----------------------------------------------------

func TestConnectionLiveness(t *testing.T) {
	st := NewState()
	st.StartConnection()
	if s := st.Snap(); s.Attempts != 1 || s.Connected {
		t.Errorf("after the first attempt: attempts=%d connected=%v, want 1 false", s.Attempts, s.Connected)
	}
	before := time.Now()
	st.Received()
	after := time.Now()
	if !st.Snap().Connected {
		t.Error("a parsed frame did not mark the link connected")
	}
	if c, _ := st.EQView(); !c {
		t.Error("EQView does not share the link state")
	}
	rx := st.LastRx()
	if rx.Before(before) || rx.After(after) {
		t.Errorf("LastRx = %v, want within the Received call", rx)
	}
	if d := st.DiagnosticView().LastRx; !d.Equal(rx) {
		t.Errorf("DiagnosticView().LastRx = %v, want %v", d, rx)
	}

	st.Disconnect()
	st.Disconnect() // idempotent
	if st.Snap().Connected {
		t.Error("Disconnect left the link connected")
	}
	if c, _ := st.EQView(); c {
		t.Error("EQView still connected after Disconnect")
	}
	if !st.LastRx().Equal(rx) {
		t.Error("Disconnect reset LastRx; only a new attempt does")
	}

	// a new attempt counts and forgets the last connection's latest frame
	st.StartConnection()
	if s := st.Snap(); s.Attempts != 2 {
		t.Errorf("attempts = %d, want 2", s.Attempts)
	}
	if !st.LastRx().IsZero() {
		t.Error("StartConnection kept the old connection's LastRx")
	}
}

// ---- probes -----------------------------------------------------------------

func TestSetLSSDP(t *testing.T) {
	st := NewState()
	t0 := time.Now()
	st.SetLSSDP(nil) // an unanswered probe
	d := st.DiagnosticView()
	if d.LSSDP != nil || d.Snapshot.LSSDPAlive {
		t.Errorf("an unanswered probe reads alive: %+v", d.LSSDP)
	}
	if d.LSSDPProbeAt.Before(t0) || !d.LSSDPOKAt.IsZero() || !d.Snapshot.LSSDPAt.IsZero() {
		t.Errorf("probeAt=%v okAt=%v, want a probe time and no answer time", d.LSSDPProbeAt, d.LSSDPOKAt)
	}

	in := &LSSDPInfo{FW: "AR241CP_8747.29.2", State: "0", NetMode: "1"}
	st.SetLSSDP(in)
	in.FW = "mutated" // the caller's struct is copied, not kept
	d = st.DiagnosticView()
	if d.LSSDP == nil || *d.LSSDP != (LSSDPInfo{FW: "AR241CP_8747.29.2", State: "0", NetMode: "1"}) {
		t.Fatalf("LSSDP = %+v", d.LSSDP)
	}
	if !d.Snapshot.LSSDPAlive || d.LSSDPOKAt.IsZero() || !d.LSSDPOKAt.Equal(d.LSSDPProbeAt) {
		t.Errorf("an answer: alive=%v okAt=%v probeAt=%v, want alive and equal times",
			d.Snapshot.LSSDPAlive, d.LSSDPOKAt, d.LSSDPProbeAt)
	}
	if s := st.Snap(); !s.LSSDPAt.Equal(d.LSSDPOKAt) || !s.LSSDPProbeAt.Equal(d.LSSDPProbeAt) {
		t.Errorf("Snap's LSSDP times %v/%v differ from the diagnostics' %v/%v",
			s.LSSDPAt, s.LSSDPProbeAt, d.LSSDPOKAt, d.LSSDPProbeAt)
	}
	okAt := d.LSSDPOKAt

	// a later miss drops the answer but keeps when the last one landed
	st.SetLSSDP(nil)
	d = st.DiagnosticView()
	if d.LSSDP != nil || d.Snapshot.LSSDPAlive {
		t.Error("a missed probe kept the old answer")
	}
	if !d.LSSDPOKAt.Equal(okAt) || d.LSSDPProbeAt.Before(okAt) {
		t.Errorf("okAt=%v probeAt=%v, want the last answer's time kept and a newer probe", d.LSSDPOKAt, d.LSSDPProbeAt)
	}
}

func TestSetSpotifyZC(t *testing.T) {
	st := NewState()
	st.SetSpotifyZC(nil, 0) // not even found over mDNS
	d := st.DiagnosticView()
	if d.SpotifyZC != nil || d.ZCPort != 0 || d.ZCProbeAt.IsZero() || !d.ZCOKAt.IsZero() {
		t.Errorf("unfound: zc=%+v port=%d probeAt=%v okAt=%v", d.SpotifyZC, d.ZCPort, d.ZCProbeAt, d.ZCOKAt)
	}

	in := &SpotifyZC{StatusString: "OK", ActiveUser: "lucas", LibraryVersion: "3.240.0"}
	st.SetSpotifyZC(in, 4070)
	in.ActiveUser = "mutated"
	d = st.DiagnosticView()
	if d.SpotifyZC == nil || *d.SpotifyZC != (SpotifyZC{StatusString: "OK", ActiveUser: "lucas", LibraryVersion: "3.240.0"}) {
		t.Fatalf("SpotifyZC = %+v", d.SpotifyZC)
	}
	if d.ZCPort != 4070 || d.ZCOKAt.IsZero() || !d.ZCOKAt.Equal(d.ZCProbeAt) {
		t.Errorf("answered: port=%d okAt=%v probeAt=%v", d.ZCPort, d.ZCOKAt, d.ZCProbeAt)
	}
	okAt := d.ZCOKAt

	// found over mDNS but the endpoint did not answer
	st.SetSpotifyZC(nil, 4070)
	d = st.DiagnosticView()
	if d.SpotifyZC != nil || d.ZCPort != 4070 || !d.ZCOKAt.Equal(okAt) {
		t.Errorf("unanswered: zc=%+v port=%d okAt=%v (want nil, 4070, %v)", d.SpotifyZC, d.ZCPort, d.ZCOKAt, okAt)
	}
}

// The Spotify Connect device ID names the box, not the engine's state: it
// stays through an unanswered probe and through an answer that carries none
// (one the worker could not tie to this box), and only another ID replaces
// it. It is stripped like every device string.
func TestSpotifyDeviceOutlivesTheAnswer(t *testing.T) {
	st := NewState()
	if got := st.SpotifyDevice(); got != "" {
		t.Fatalf("before any answer: %q", got)
	}
	st.SetSpotifyZC(&SpotifyZC{StatusString: "OK"}, 4070)
	if got := st.SpotifyDevice(); got != "" {
		t.Fatalf("an answer without an ID named a device: %q", got)
	}
	st.SetSpotifyZC(&SpotifyZC{DeviceID: "abc\x1b123"}, 4070)
	if got := st.SpotifyDevice(); got != "abc123" {
		t.Fatalf("SpotifyDevice = %q, want abc123", got)
	}
	st.SetSpotifyZC(nil, 4070) // found, unanswered
	st.SetSpotifyZC(nil, 0)    // not even found
	if got := st.SpotifyDevice(); got != "abc123" {
		t.Errorf("after unanswered probes: %q, want abc123 kept", got)
	}
	st.SetSpotifyZC(&SpotifyZC{StatusString: "OK"}, 4070)
	if d := st.DiagnosticView(); st.SpotifyDevice() != "abc123" || d.SpotifyZC == nil || d.SpotifyZC.DeviceID != "" {
		t.Errorf("after an answer with no ID: device %q, answer %+v; want abc123 kept beside the ID-less answer",
			st.SpotifyDevice(), d.SpotifyZC)
	}
	st.SetSpotifyZC(&SpotifyZC{DeviceID: "def456"}, 4070)
	if got := st.SpotifyDevice(); got != "def456" {
		t.Errorf("a new ID: %q, want def456", got)
	}
}

// ---- firmware update check --------------------------------------------------

// The request is handed over once an LSSDP answer has arrived; until then it
// stays pending and reads as held for the build. A build of the wrong shape
// is handed over too, so the worker's OTACheck can turn it into the
// "unrecognised firmware string" verdict: held, it read "checking…" for the
// rest of the run.
func TestTakeOTARequestWaitsForLSSDP(t *testing.T) {
	st := NewState()
	st.RequestOTA()
	if build, ok := st.TakeOTARequest(); ok || build != "" {
		t.Errorf("no LSSDP answer: handed over (%q, %v), want held back", build, ok)
	}
	if d := st.DiagnosticView(); !d.OTAPending || !d.OTAHeld {
		t.Errorf("held request: pending=%v held=%v, want both", d.OTAPending, d.OTAHeld)
	}
	st.SetLSSDP(&LSSDPInfo{FW: "AR241CP_8747.29.2"})
	if build, ok := st.TakeOTARequest(); !ok || build != "AR241CP_8747" {
		t.Errorf("after an answer: (%q, %v)", build, ok)
	}
	if d := st.DiagnosticView(); !d.OTAPending || d.OTAHeld {
		t.Errorf("in flight: pending=%v held=%v, want pending only", d.OTAPending, d.OTAHeld)
	}

	cases := []struct {
		name  string
		fw    string
		build string // what goes to the worker
		valid bool   // whether OTACheck may send it
	}{
		{"garbage", "garbage", "garbage", false},
		{"full FW", "AR241CP_8747.29.2", "AR241CP_8747", true},
		{"stripped control", "AR241CP_87\x1b47.29", "AR241CP_8747", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := NewState()
			st.SetLSSDP(&LSSDPInfo{FW: c.fw})
			st.RequestOTA()
			build, ok := st.TakeOTARequest()
			if !ok || build != c.build {
				t.Errorf("TakeOTARequest = (%q, %v), want (%q, true)", build, ok, c.build)
			}
			if ValidBuild(build) != c.valid {
				t.Errorf("ValidBuild(%q) = %v, want %v", build, !c.valid, c.valid)
			}
		})
	}
}

// A request stays pending until the vendor's answer lands, not only until the
// worker takes it; SetOTA ends the check in flight, and a u pressed during
// the check survives that answer.
func TestOTAHandshake(t *testing.T) {
	st := NewState()
	st.SetLSSDP(&LSSDPInfo{FW: "AR241CP_8747.29.2"})
	st.RequestOTA()
	if !st.DiagnosticView().OTAPending {
		t.Error("a raised request is not pending")
	}
	if build, ok := st.TakeOTARequest(); !ok || build != "AR241CP_8747" {
		t.Fatalf("TakeOTARequest = (%q, %v)", build, ok)
	}
	if _, ok := st.TakeOTARequest(); ok {
		t.Error("the request was handed over twice")
	}
	if !st.DiagnosticView().OTAPending {
		t.Error("taken but unanswered: the check is in flight and must read pending")
	}
	at := time.Now()
	st.SetOTA(OTAInfo{At: at, Asked: "AR241CP_8747", UpToDate: false, Offered: "AR241CP_8800",
		PackageURL: "https://example.invalid/b.zip"})
	d := st.DiagnosticView()
	if d.OTAPending {
		t.Error("answered: nothing is pending any more")
	}
	want := OTAInfo{At: at, Asked: "AR241CP_8747", Offered: "AR241CP_8800", PackageURL: "https://example.invalid/b.zip"}
	if d.OTA == nil || *d.OTA != want {
		t.Errorf("OTA = %+v, want %+v", d.OTA, want)
	}

	// a second u during a check survives the first answer
	st.RequestOTA()
	if _, ok := st.TakeOTARequest(); !ok {
		t.Fatal("the second request was not handed over")
	}
	st.RequestOTA()
	st.SetOTA(OTAInfo{At: time.Now(), Err: "timeout"})
	if !st.DiagnosticView().OTAPending {
		t.Error("a request raised mid-check was lost with the answer")
	}
}

// The OTA worker sleeps on OTAWake: a request wakes it, so does an LSSDP
// answer landing while a request is held for its build; several requests
// before it wakes are one wake, and an answer with nothing held is none.
func TestOTAWakeFollowsRequestsAndTheBuild(t *testing.T) {
	st := NewState()
	st.SetLSSDP(&LSSDPInfo{FW: "AR241CP_8747.29.2"})
	if otaWoke(st) {
		t.Error("an LSSDP answer with no request held woke the worker")
	}
	st.RequestOTA()
	st.RequestOTA()
	if !otaWoke(st) || otaWoke(st) {
		t.Error("two requests before the worker woke, want exactly one wake")
	}
	// held: no build yet; the answer that brings one wakes the worker
	st2 := NewState()
	st2.RequestOTA()
	if !otaWoke(st2) {
		t.Fatal("the request did not wake the worker")
	}
	if _, ok := st2.TakeOTARequest(); ok {
		t.Fatal("handed over without a build")
	}
	st2.SetLSSDP(&LSSDPInfo{FW: "AR241CP_8747.29.2"})
	if !otaWoke(st2) {
		t.Error("the build landing for a held request did not wake the worker")
	}
	if build, ok := st2.TakeOTARequest(); !ok || build != "AR241CP_8747" {
		t.Errorf("after the wake: (%q, %v)", build, ok)
	}
}

// otaWoke drains one wake if there is one.
func otaWoke(st *State) bool {
	select {
	case <-st.OTAWake():
		return true
	default:
		return false
	}
}

func TestFirmwareBuild(t *testing.T) {
	for in, want := range map[string]string{
		"AR241CP_8747.29.2": "AR241CP_8747",
		"AR241CP_8747":      "AR241CP_8747",
		"":                  "",
	} {
		if got := FirmwareBuild(in); got != want {
			t.Errorf("FirmwareBuild(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]bool{
		"AR241CP_8747": true, "AR241CP_8747.29.2": false, "": false,
		"ar241cp_8747": false, "AR241CE_8530; drop": false, "A_8747": false, "AR241CP_123456789": false,
	} {
		if got := ValidBuild(in); got != want {
			t.Errorf("ValidBuild(%q) = %v, want %v", in, got, want)
		}
	}
}

// ---- concurrency ------------------------------------------------------------

// Every setter races every reader. Run under -race: a setter that writes
// outside the lock, or mutates a value a reader already holds (a published
// Track, LSSDPInfo, SpotifyZC, OTAInfo), fails here. The readers also check
// the invariants a frame relies on.
func TestStateIsSafeForConcurrentUse(t *testing.T) {
	const rounds = 300
	st := NewState()
	var wg sync.WaitGroup
	run := func(f func(i int)) {
		wg.Go(func() {
			for i := range rounds {
				f(i)
			}
		})
	}
	// the tunnel worker
	run(func(i int) {
		st.StartConnection()
		st.Received()
		st.ApplyStatus([]string{"NET", "BT"}[i%2], i%3 == 0, i%120, i%2 == 0)
		st.ApplyVolume(i - 50)
		st.ApplyMute(i%2 == 1)
		st.ApplyPlaying(i%4 == 1)
		st.ApplySource("NET")
		st.ApplyTrackField(FieldTitle, fmt.Sprint("t", i))
		st.ApplyTrackField(FieldArtist, fmt.Sprint("a", i))
		st.ApplyTrackField(FieldAlbum, fmt.Sprint("b", i))
		st.ApplyVendor([]string{"spotify", "tidal"}[i%2])
		st.ApplyVersion(fmt.Sprint(i))
		st.ApplyTunnel("BAS", i%21-10)
		st.SetEQPresets([]string{"Flat", fmt.Sprint(i)})
		st.Note(fmt.Sprint("note ", i))
		if i%7 == 0 {
			st.Disconnect()
		}
		if v, ok := st.TakeVolumeBridge(); ok && (v < 0 || v > 100) {
			t.Errorf("bridge level %d outside 0..100", v)
		}
	})
	// the keyboard
	run(func(i int) {
		st.ToggleOptimistic()
		st.PauseOptimistic()
		st.SetVol(i)
		st.AdjustVol([]int{math.MaxInt, -3, 5, math.MinInt}[i%4])
		st.ToggleMute()
		st.SetEQLocal("TRE", i%21-10)
		st.SetProbeQuiet(i%2 == 0)
		st.RequestOTA()
		st.Preload(i)
		st.PreloadEQ(map[string]int{"MID": i % 21})
	})
	// the probes and the OTA worker
	run(func(i int) {
		if i%3 == 0 {
			st.SetLSSDP(nil)
		} else {
			st.SetLSSDP(&LSSDPInfo{FW: "AR241CP_8747.29.2", State: fmt.Sprint(i)})
		}
		st.SetSpotifyZC(&SpotifyZC{ActiveUser: fmt.Sprint(i)}, i)
		if _, ok := st.TakeOTARequest(); ok {
			st.SetOTA(OTAInfo{At: time.Now(), Asked: "AR241CP_8747", Err: fmt.Sprint(i)})
		}
		_ = st.ProbeWanted()
	})
	// the TUI: two readers, each checking what it holds stays as it was
	for range 2 {
		run(func(int) {
			s := st.Snap()
			if s.Vol < 0 || s.Vol > 100 {
				t.Errorf("Vol %d outside 0..100", s.Vol)
			}
			var held Track
			if s.Track != nil {
				held = *s.Track
			}
			d := st.DiagnosticView()
			var lssdp LSSDPInfo
			if d.LSSDP != nil {
				lssdp = *d.LSSDP
			}
			var zc SpotifyZC
			if d.SpotifyZC != nil {
				zc = *d.SpotifyZC
			}
			var ota OTAInfo
			if d.OTA != nil {
				ota = *d.OTA
			}
			_, vals := st.EQView()
			for k := range vals {
				vals[k]++
			}
			names := st.EQPresets()
			for i := range names {
				names[i] = strings.ToUpper(names[i])
			}
			_, _ = st.EQValue("BAS")
			_ = st.LastRx()
			// the published values a renderer holds never change under it
			if s.Track != nil && *s.Track != held {
				t.Errorf("a published Track changed: %+v -> %+v", held, *s.Track)
			}
			if d.LSSDP != nil && *d.LSSDP != lssdp {
				t.Error("a published LSSDPInfo changed")
			}
			if d.SpotifyZC != nil && *d.SpotifyZC != zc {
				t.Error("a published SpotifyZC changed")
			}
			if d.OTA != nil && *d.OTA != ota {
				t.Error("a published OTAInfo changed")
			}
		})
	}
	wg.Wait()
}

// TestSourceChangeDropsTheService: after the input moves (NET → BT) the latest
// VND word no longer names what plays, so the player must not keep saying
// "Spotify".
func TestSourceChangeDropsTheService(t *testing.T) {
	st := NewState()
	st.ApplySource("NET")
	st.ApplyVendor("spotify")
	st.ApplyTrackField(FieldTitle, "Song")
	st.ApplyStatus("BT", false, 40, true)
	if s := st.Snap(); s.Service != "" || s.Track != nil || s.Source != "BT" {
		t.Errorf("after NET → BT: service %q, track %+v, source %q", s.Service, s.Track, s.Source)
	}
}

// A level another app sets inside lp10's own volume hold updates the
// register only (firmware 8747); the first reading after the hold must still
// bridge it, though the held reading already moved devVol to that level.
func TestForeignLevelInsideTheHoldIsBridged(t *testing.T) {
	st := NewState()
	st.ApplyVolume(30)
	takeBridge(t, st, 30, true)
	st.SetVol(40)      // lp10's key: VOL:40 goes out and reaches the room
	st.ApplyVolume(40) // its echo, held
	st.ApplyVolume(25) // the Spotify slider 1s later: register only, held
	takeBridge(t, st, 0, false)
	expireVolHold(st)
	st.ApplyVolume(25) // the next poll after the hold
	if got := st.Snap().Vol; got != 25 {
		t.Fatalf("Vol = %d, want 25 on screen", got)
	}
	takeBridge(t, st, 25, true) // the room is at 40 until 25 goes through the MCU
	st.ApplyVolume(25)
	takeBridge(t, st, 0, false) // once
}

// A stop after playing is a pause, with or without a named track; a box that
// has not played this run is idle, and so is one whose input changed.
func TestPausedIsNotIdle(t *testing.T) {
	st := NewState()
	st.ApplyStatus("NET", false, 40, false)
	if s := st.Snap(); s.Paused {
		t.Error("a box that has not played is not paused")
	}
	st.ApplyPlaying(true)
	st.ToggleOptimistic()
	if s := st.Snap(); !s.Paused || s.Playing {
		t.Errorf("after a pause: %+v", s)
	}
	st.ApplyStatus("BT", false, 40, false)
	if st.Snap().Paused {
		t.Error("another input has nothing paused")
	}
}

// The host a search during the run found the device at: "" until one moved
// it, control-stripped on the way in (it is what the LAN answered, and the
// system view prints it), and part of the diagnostics' one-lock view.
func TestHostMovedDuringTheRun(t *testing.T) {
	st := NewState()
	if st.Host() != "" || st.DiagnosticView().Host != "" {
		t.Fatalf("a fresh State names a host: %q / %q", st.Host(), st.DiagnosticView().Host)
	}
	st.SetHost("192.168.1.57")
	if st.Host() != "192.168.1.57" || st.DiagnosticView().Host != "192.168.1.57" {
		t.Errorf("host = %q, diagnostics %q, want the address set", st.Host(), st.DiagnosticView().Host)
	}
	st.SetHost("own\x1b]0;x\x07ed.local")
	if h := st.Host(); h != "own]0;xed.local" {
		t.Errorf("host = %q, want the ESC and BEL stripped", h)
	}
}
