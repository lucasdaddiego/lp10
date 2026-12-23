package mediakey

import "testing"

func TestClassify(t *testing.T) {
	cases := map[int]Key{
		nxKeyPlay:   PlayPause,
		nxKeyNext:   Next,
		nxKeyPrev:   Prev,
		nxKeyFast:   Next,    // NX_KEYTYPE_FAST skips like next
		nxKeyRewind: Prev,    // NX_KEYTYPE_REWIND like previous
		0:           KeyNone, // NX_KEYTYPE_SOUND_UP — volume, out of scope
	}
	for code, want := range cases {
		if got := classify(code); got != want {
			t.Errorf("classify(%d) = %v, want %v", code, got, want)
		}
	}
}

// aux is the data1 of an aux-button event as the system builds it: the key
// code, the key state, the auto-repeat flag.
func aux(keyCode, keyState int, repeat bool) int {
	d := keyCode<<16 | keyState<<8
	if repeat {
		d |= 1
	}
	return d
}

const nxKeyUp = 0x0B // the key state of a release

func TestDecodeAux(t *testing.T) {
	for _, tc := range []struct {
		data1   int
		code    int
		state   int
		repeat  bool
		comment string
	}{
		{0x00100A00, nxKeyPlay, nxKeyDown, false, "play pressed"},
		{0x00100A01, nxKeyPlay, nxKeyDown, true, "play held: the press again"},
		{0x00100B00, nxKeyPlay, nxKeyUp, false, "play released"},
		{0x00130A00, nxKeyFast, nxKeyDown, false, "fast pressed"},
		{0x00140B00, nxKeyRewind, nxKeyUp, false, "rewind released"},
		{aux(nxKeyNext, nxKeyDown, true), nxKeyNext, nxKeyDown, true, "next held"},
		{0, 0, 0, false, "nothing set"},
	} {
		code, state, repeat := decodeAux(tc.data1)
		if code != tc.code || state != tc.state || repeat != tc.repeat {
			t.Errorf("%s: decodeAux(%#x) = (%d, %#x, %v), want (%d, %#x, %v)", tc.comment, tc.data1, code, state, repeat, tc.code, tc.state, tc.repeat)
		}
	}
}

func TestDecide(t *testing.T) {
	// Unhandled key: never act, never swallow, regardless of connection.
	if act, sw := decide(KeyNone, nxKeyDown, false, true); act || sw {
		t.Errorf("KeyNone -> (%v,%v), want (false,false)", act, sw)
	}
	// Disconnected: pass a handled key through untouched, repeats included.
	if act, sw := decide(PlayPause, nxKeyDown, false, false); act || sw {
		t.Errorf("disconnected -> (%v,%v), want (false,false)", act, sw)
	}
	if act, sw := decide(PlayPause, nxKeyDown, true, false); act || sw {
		t.Errorf("disconnected repeat -> (%v,%v), want (false,false)", act, sw)
	}
	// Connected key-down: act and swallow.
	if act, sw := decide(Next, nxKeyDown, false, true); !act || !sw {
		t.Errorf("down connected -> (%v,%v), want (true,true)", act, sw)
	}
	// Connected key-up: swallow (hide the paired edge) but don't act.
	if act, sw := decide(Next, nxKeyUp, false, true); act || !sw {
		t.Errorf("up connected -> (%v,%v), want (false,true)", act, sw)
	}
	// Connected auto-repeat: the same press still held. Swallowed like the
	// press, and never a second action.
	if act, sw := decide(PlayPause, nxKeyDown, true, true); act || !sw {
		t.Errorf("repeat connected -> (%v,%v), want (false,true)", act, sw)
	}
}

// A held key from the event's raw data1 to the decision, as the tap callback
// runs it: one action for the press, none for its repeats or the release, and
// every one of them consumed. Fast and rewind go the same way as next and
// previous.
func TestAHeldKeyActsOnce(t *testing.T) {
	for _, keyCode := range []int{nxKeyPlay, nxKeyNext, nxKeyPrev, nxKeyFast, nxKeyRewind} {
		events := []int{aux(keyCode, nxKeyDown, false)}
		for range 5 {
			events = append(events, aux(keyCode, nxKeyDown, true))
		}
		events = append(events, aux(keyCode, nxKeyUp, false))
		acts := 0
		for i, data1 := range events {
			code, state, repeat := decodeAux(data1)
			act, swallow := decide(classify(code), state, repeat, true)
			if act {
				acts++
			}
			if !swallow {
				t.Errorf("key %d, event %d (%#x) was passed on to other apps", keyCode, i, data1)
			}
			if act != (i == 0) {
				t.Errorf("key %d, event %d (%#x): act = %v, want an action for the press alone", keyCode, i, data1, act)
			}
		}
		if acts != 1 {
			t.Errorf("key %d held: %d actions, want 1", keyCode, acts)
		}
	}
}
