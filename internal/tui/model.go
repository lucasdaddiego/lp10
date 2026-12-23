// The Bubble Tea model: its fields (controller + render state), construction,
// and the terminal-geometry probe. The message loop lives in update.go, key
// dispatch in keys.go, rendering in view.go, player.go and a file per view.

package tui

import (
	"os"
	"syscall"
	"time"
	"unsafe"

	tea "charm.land/bubbletea/v2"

	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
	"github.com/lucasdaddiego/lp10/internal/sweep"
	"github.com/lucasdaddiego/lp10/internal/workers"
)

// Display/timing constants.
const (
	FlashDuration        = 350 * time.Millisecond
	ErrorDisplayDuration = 4 * time.Second
	MaxTitleLength       = 120

	// diagErrWindow is how long the diagnostics keep showing a transient
	// error after it was recorded (age-stamped). Longer than the dashboard's
	// ErrorDisplayDuration — the diagnostics are where one goes to
	// investigate AFTER the flash — but bounded, so a long-recovered hiccup
	// can't sit under a healthy masthead reading as a live fault.
	diagErrWindow = 60 * time.Second

	// Below this size (rows × cols) the window is one line.
	MiniRows = 9
	MiniCols = 58
)

// view is which screen the frame shows. Exactly one is up at a time: the
// player, or one of the three others reached by number, letter or tab — and
// the help page behind ?. The header's tabs name them in this order.
type view int

const (
	viewPlayer view = iota
	viewSearch
	viewEQ
	viewDiag
	viewHelp
)

// numberedViews is how many views the 1-4 keys (and tab) reach; help sits
// outside the cycle and behind ? alone.
const numberedViews = 4

// viewNames labels the tabs, in view order.
var viewNames = [...]string{"playing", "search", "sound", "system", "help"}

// miniMode reports whether the terminal is too small for the dashboard, so only
// the one-line mini view renders (no EQ pane). Key dispatch and syncViews
// consult this (the view has its own rows==0 guard), so before the first
// WindowSizeMsg it reports mini: nothing is drawn yet, and scripted input racing
// startup (`tmux send-keys "e" Left`) must not adjust an invisible equalizer
// through the gap.
func (m *model) miniMode() bool {
	return m.rows < MiniRows || m.cols < MiniCols
}

// model is the Bubble Tea model: controller logic plus render state.
type model struct {
	st   *protocol.State
	cfg  config.Config
	cmds chan workers.Command

	view  view // the screen on show (viewPlayer … viewHelp)
	barOn bool // the now-playing bar is under it (windowRows)

	// the notice line (notice.go): what it says, until when, and in which pen
	notice      string
	noticeUntil time.Time
	noticeWarn  bool
	// connection tracking for the notices: the last seen state, whether a
	// connection ever came up this run, and when the connect summary is due
	wasConnected  bool
	connectedOnce bool
	summaryDue    time.Time

	// diagScroll is the diagnostics read-out's scroll offset (rows) when it is
	// taller than the frame; the render clamps it
	diagScroll int

	// baseline is the last `lp10 sweep` (nil: none saved); the diagnostics
	// name what has moved since it
	baseline *sweep.Report

	// theme selection: the terminal's background as reported (nil until it
	// answers), and whether the palette was built for a dark background
	bgDark     *bool
	themeDark  bool
	eqFocus    int  // EQ-strip display position (index into eqOrder)
	eqScroll   int  // first slider row drawn when the frame is too short for all nine (see eqWindow)
	frame      int  // animation frame for the art motif (advances while playing)
	motifLive  bool // the plasma motif was actually drawn last render (gates the fast frame tick)
	searchLive bool // the connecting search figure was drawn last render (keeps the frame clock ticking while idle)
	scroll     int  // tick counter driving the now-playing marquee (advances every tick)

	// sleep timer (sleep.go): sleepAt is the host-side deadline at which the
	// logic tick pauses playback (zero == off); sleepPreset is the index into
	// sleepPresets the 's' key last armed, so repeated presses step upward.
	sleepAt     time.Time
	sleepPreset int

	// the search view (search.go): the Spotify client and what is on screen
	sp     *spotify.Client
	search searchState
	// what is playing (now.go), its cover as drawn (art.go) and its colour
	now nowState
	// nextShown is how many rows of "Up next" the last render drew: with none
	// on screen there is nothing to pick from.
	nextShown int
	hush      hush
	// wheelOff: this run told the terminal not to turn the wheel into arrow
	// keys (altScroll), so Run tells it to go on doing so at the end.
	wheelOff bool
	covers   coverMode
	artKey   artKey
	artLines []string
	kittyTx  string // an image for the terminal, sent by the next Update
	// kittySent: an image went to the terminal this run, so Run deletes it on
	// the way out. resizedAt is when the window last changed size: the image
	// waits until a drag has ended (coverSettle).
	kittySent bool
	resizedAt time.Time
	tint      *tint
	// pending are commands a key handler wants run; dispatch hands them over
	pending []tea.Cmd

	rows, cols   int
	cellW, cellH int // terminal cell size in device px (0 if unknown); squares the art box
	curTitle     string

	// motif cache: the plasma is a pure function of (w,h,frame), so a frozen
	// frame (paused/idle) or any non-tick re-render reuses the last block
	// instead of rebuilding 72 styled cells ~10x/sec. Byte-identical output.
	motifBlk []string
	motifKey [3]int // w, h, frame the cache was built for

	interrupted bool // Ctrl-C, so Run can exit 130 (128 + SIGINT)

	sty *theme
}

func newModel(st *protocol.State, cfg config.Config, cmds chan workers.Command) *model {
	m := &model{
		st: st, cfg: cfg, cmds: cmds,
		sp:     spotify.New(""), // Run swaps in the one with the saved login
		covers: terminalCoverMode(),
	}
	m.cellW, m.cellH = cellPixelSize() // refreshed on every resize; squares the art box
	// The window title rides every tea.View, so seed it before the first frame —
	// otherwise the opening frames would carry an empty title until the first
	// logic tick recomputes it.
	m.curTitle = m.computeTitle(st.Snap())
	return m
}

// cellPixelSize reports the terminal's cell size in device pixels (width, height)
// via TIOCGWINSZ, or (0, 0) when the terminal doesn't report pixel dimensions (or
// stdout isn't a tty, e.g. in tests). The player uses it to draw the art box
// square in pixels rather than in cells.
func cellPixelSize() (w, h int) {
	var ws struct{ rows, cols, xpix, ypix uint16 }
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(),
		uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws))); errno != 0 {
		return 0, 0
	}
	if ws.cols == 0 || ws.rows == 0 || ws.xpix == 0 || ws.ypix == 0 {
		return 0, 0
	}
	return int(ws.xpix) / int(ws.cols), int(ws.ypix) / int(ws.rows)
}
