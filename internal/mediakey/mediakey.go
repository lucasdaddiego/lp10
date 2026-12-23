// Package mediakey captures the macOS keyboard's media transport keys
// (play/pause, next, previous) system-wide, so lp10 can drive the device even
// when its terminal window doesn't have focus. It is a no-op on non-macOS
// platforms.
//
// On macOS it installs a CoreGraphics session event tap (see mediakey_darwin.m)
// on its own locked OS thread with a CFRunLoop. Captured keys are classified
// here (classify) and, while the caller reports the device connected, consumed
// so other media apps don't also react (decide); when disconnected they pass
// through untouched. Installing the tap needs Accessibility permission granted to
// the host terminal app.
package mediakey

// Key is a media transport key forwarded to the caller.
type Key int

const (
	KeyNone   Key = iota // not a transport key we handle
	PlayPause            // NX_KEYTYPE_PLAY
	Next                 // NX_KEYTYPE_NEXT / NX_KEYTYPE_FAST
	Prev                 // NX_KEYTYPE_PREVIOUS / NX_KEYTYPE_REWIND
)

// Config wires the tap to the application.
type Config struct {
	// OnKey is called (on the tap's thread) for each handled key press — once
	// per press, however long the key is held — while Connected reports true.
	// It must be safe to call from another goroutine and
	// must not block — hand the event off (e.g. tea.Program.Send) and return.
	OnKey func(Key)
	// Connected reports whether lp10 is currently connected to the device. When
	// false the tap passes media keys through to other apps untouched; when true
	// it consumes them. Called on the tap's thread for every media key.
	Connected func() bool
	// OnActive, if set, is called (on the tap's thread) when the tap becomes
	// active after an earlier failed attempt — i.e. Accessibility was granted
	// while lp10 was already running and the retry loop re-armed. It is NOT called
	// on a clean first install, so the normal path stays silent.
	OnActive func()
}

// NX_KEYTYPE_* aux-key codes carried in a macOS system-defined event's data1.
const (
	nxKeyPlay   = 16
	nxKeyNext   = 17
	nxKeyPrev   = 18
	nxKeyFast   = 19
	nxKeyRewind = 20
)

// classify maps an NX aux-key code to the Key we forward (KeyNone otherwise).
func classify(keyCode int) Key {
	switch keyCode {
	case nxKeyPlay:
		return PlayPause
	case nxKeyNext, nxKeyFast:
		return Next
	case nxKeyPrev, nxKeyRewind:
		return Prev
	}
	return KeyNone
}

// nxKeyDown is the key state of a press in a system-defined aux-button event
// (0x0B is a release).
const nxKeyDown = 0x0A

// decodeAux splits the data1 of a system-defined aux-button event: the NX key
// code in its high word, the key state in the next byte, and in the low bit
// the auto-repeat flag, which marks a press sent again because the key is
// still held.
func decodeAux(data1 int) (keyCode, keyState int, repeat bool) {
	return data1 >> 16 & 0xFFFF, data1 >> 8 & 0xFF, data1&1 != 0
}

// decide reports whether to fire the action (act) and whether to consume the
// event so other apps never see it (swallow), given the classified key, its
// key state, whether the event is an auto-repeat, and whether the device is
// connected. While connected we swallow every event of a handled key (so no
// app sees a half event) but act only on the press itself: a repeat is the
// same press still held, and acting on it would toggle play/pause, or skip a
// track, once more per repeat. An unhandled key or a disconnected device
// passes through untouched.
func decide(k Key, keyState int, repeat, connected bool) (act, swallow bool) {
	if k == KeyNone || !connected {
		return false, false
	}
	return keyState == nxKeyDown && !repeat, true
}
