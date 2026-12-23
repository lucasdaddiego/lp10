// Program lifecycle: Run wires State, the worker goroutines, the media-key tap,
// and the Bubble Tea program together, and tears them down on exit. The model
// itself lives in model.go; see display.go for the package doc.

package tui

import (
	"fmt"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/lucasdaddiego/lp10/internal/artwork"
	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/mediakey"
	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/spotify"
	"github.com/lucasdaddiego/lp10/internal/sweep"
	"github.com/lucasdaddiego/lp10/internal/workers"
)

// startupNote composes the single startup note from the config-load warning
// and the media-key error. State keeps ONE note slot, so the two must share it
// — noted separately, the media-keys note would overwrite an earlier config
// warning before the first paint (exactly on a first run, where Accessibility
// isn't granted yet and a config typo matters most). The config warning leads
// so it survives clipping on a narrow terminal.
func startupNote(warn string, keyErr error) string {
	if keyErr != nil {
		if warn != "" {
			warn += " · "
		}
		warn += "media keys off — " + keyErr.Error()
	}
	return warn
}

// renderFPS caps the renderer's flush rate (see Run).
const renderFPS = 15

// mediaKeysEnv set empty switches the media-key tap off, the way the other
// LP10_* switches read: unset, or any value, leaves it on.
const mediaKeysEnv = "LP10_MEDIAKEYS"

func mediaKeysWanted() bool {
	v, set := os.LookupEnv(mediaKeysEnv)
	return !set || v != ""
}

// mediaKeyConfig is the media-key tap's wiring: it consumes the keys only
// while connected, and hands each one to the program (send) as a mediaKeyMsg.
// The tap re-arming goes the same way, as a mediaKeysOnMsg.
func mediaKeyConfig(st *protocol.State, send func(tea.Msg)) mediakey.Config {
	return mediakey.Config{
		Connected: func() bool { return st.Snap().Connected },
		OnKey: func(k mediakey.Key) {
			if action, ok := keyToAction(k); ok {
				send(mediaKeyMsg{action: action})
			}
		},
		// Fires only when the tap re-arms after an earlier denial (Accessibility
		// granted mid-session), confirming the keys are now live.
		OnActive: func() { send(mediaKeysOnMsg{}) },
	}
}

// Run wires up State, the worker goroutines, and the Bubble Tea program, then
// tears everything down on exit. Returns the process exit code: 0 clean quit,
// 130 Ctrl-C, 143 SIGTERM/SIGHUP.
func Run(cfg config.Config) (int, error) {
	st := protocol.NewState()
	background := workers.StartRuntime(st, cfg)

	m := newModel(st, cfg, background.Commands)
	m.baseline = sweep.Load(config.SweepPath(cfg)) // the last `lp10 sweep`, for the diagnostics' since-sweep row
	m.sp = spotify.New(config.SpotifyPath())
	// The alt screen and window title ride tea.View under bubbletea v2 (see
	// model.View). The frame rate is capped well under the default 60: the
	// renderer re-parses the whole frame on every flush whether or not it
	// changed, so on a 200×50 terminal the default cost ~7 % of a core for a
	// static view and ~17 % with the motif animating; 15 flushes a second is
	// more than the 10 Hz logic tick and the motif need, at a quarter of the
	// cost. Signal handling is Run's own, below.
	p := tea.NewProgram(m, tea.WithoutSignalHandler(), tea.WithFPS(renderFPS))

	// Media transport keys (macOS): drive the device from the keyboard's
	// play/pause, next, and prev even when lp10 isn't focused. The tap only
	// consumes the keys while connected, so they pass through to other apps when
	// the device is away. No-op on non-macOS; best-effort if the tap can't be
	// installed (Accessibility not granted) — note it and carry on.
	// LP10_MEDIAKEYS set empty leaves the keys to the other apps: the tap is
	// system-wide, so a second lp10 (or the test suite's) would take them
	// from the one in use.
	stopKeys, keyErr := func() {}, error(nil)
	if mediaKeysWanted() {
		stopKeys, keyErr = mediakey.Start(mediaKeyConfig(st, p.Send))
	}
	// Surface the startup problems (broken config, no media-key tap) as ONE
	// note: State keeps a single message slot, so noting them separately would
	// let the later clobber the earlier before the first paint ever showed it.
	if n := startupNote(cfg.Warn, keyErr); n != "" {
		st.Note(n)
	}
	defer stopKeys()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
	defer signal.Stop(sigCh)
	sigCode := &atomic.Int32{}
	sigCode.Store(-1)
	stopSig := make(chan struct{})
	sigDone := make(chan struct{})
	go func() {
		defer close(sigDone)
		select {
		case sig := <-sigCh:
			if sig == syscall.SIGINT {
				sigCode.Store(130)
			} else {
				sigCode.Store(143)
			}
			p.Quit()
		case <-stopSig:
		}
	}()

	finalModel, runErr := p.Run()
	close(stopSig)
	<-sigDone
	// Restore default signal dispositions BEFORE teardown: with the handler
	// goroutine retired, a SIGINT during a slow background.Close (the drain
	// riding out its timeout on a dead link) would otherwise land in the
	// unread channel and be swallowed — leaving Ctrl-C unable to abort the
	// teardown. The terminal is already restored (p.Run returned).
	signal.Stop(sigCh)
	stopKeys()

	m.quitHush() // Close writes what is queued
	background.Close(workers.DrainTimeout)
	fmt.Fprint(os.Stdout, "\x1b]0;\x07") // reset the terminal title
	if m.wheelOff {
		fmt.Fprint(os.Stdout, ansi.SetMode(altScroll))
	}
	if m.kittySent {
		fmt.Fprint(os.Stdout, artwork.KittyDelete(kittyImageID)) // the cover must not outlive lp10 in the terminal's memory
	}

	switch {
	case sigCode.Load() >= 0:
		return int(sigCode.Load()), nil
	case runErr != nil:
		return 1, runErr
	default:
		if fm, ok := finalModel.(*model); ok && fm.interrupted {
			return 130, nil
		}
		return 0, nil
	}
}
