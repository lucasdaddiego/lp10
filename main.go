// Command lp10 is a terminal player for the Arylic LP10 (a LibreWireless
// streamer). Run `lp10` (no arguments) for the live TUI, or `lp10 sweep` for a
// one-shot read-only inventory of the box diffed against the last one.
//
// Transport: ONE plain TCP connection to the device's control tunnel (:2018,
// the Arylic UART API relayed to the LAN, no auth). It carries the player —
// status polls, the track the device pushes on a change, play/pause, skip,
// volume and mute — and the equalizer. Firmware AR241CP_8747 removed ssh from
// the box, so nothing here logs in.
//
// Config: ~/.config/lp10/config.toml (optional) — host, name, vol_step,
// discover, theme. Unless discover=false or LP10_HOST is set, a startup mDNS
// query finds the LP10 on the LAN (am=LP10) — the device's own LSSDP responder
// (UDP:1800) gets a window when mDNS is quiet — and uses its current address,
// with host as the fallback; the search runs again when the tunnel cannot be
// dialled for a while. State: ~/.local/state/lp10/ ($XDG_STATE_HOME/lp10/).
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/discovery"
	"github.com/lucasdaddiego/lp10/internal/protocol"
	"github.com/lucasdaddiego/lp10/internal/sweep"
	"github.com/lucasdaddiego/lp10/internal/tui"
)

// discoverTimeout bounds the startup mDNS probe. A present device answers in well
// under this — the first reply early-exits (~tens of ms), and discovery.FindLP10
// retransmits within the window to ride out UDP loss — so it only bites as a brief
// delay before the cached first paint when nothing is on the LAN. Kept short for
// that reason; the configured host is the fallback.
const discoverTimeout = 1 * time.Second

const usage = "lp10: run `lp10` for the live TUI; `lp10 sweep [--json] [--no-save]` inventories the box read-only and diffs it against the last sweep; `lp10 --version` prints the build"

// versionString is what --version prints: the module version (a tag when
// installed as a module, "(devel)" from a checkout), the commit and its time
// from the VCS stamp, "(modified)" for a dirty tree, and the Go toolchain —
// the build identity a firmware or OTA bug report needs.
func versionString(bi *debug.BuildInfo) string {
	if bi == nil {
		return "lp10 (unknown build)"
	}
	v := bi.Main.Version
	if v == "" {
		v = "(devel)"
	}
	rev, at, dirty := "", "", false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			at = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	out := "lp10 " + v
	if rev != "" {
		out += " " + rev[:min(12, len(rev))]
	}
	if at != "" {
		out += " " + at
	}
	if dirty {
		out += " (modified)"
	}
	if bi.GoVersion != "" {
		out += " " + bi.GoVersion
	}
	return out
}

// finder is the injectable signature of discovery.FindLP10 / FindLP10LSSDP.
type finder func(context.Context, string, time.Duration) (discovery.Device, bool)

// signalContext is the discovery window's context: Ctrl-C or SIGTERM during
// the startup search ends it at once — and the run, with the shell's code for
// that signal — instead of after the window's timeout. finish stops listening
// and reports that code (0 when nothing arrived).
func signalContext() (ctx context.Context, finish func() int) {
	ctx, cancel := context.WithCancel(context.Background())
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	var code atomic.Int32
	go func() {
		if s, ok := <-sigs; ok {
			c := int32(130)
			if s == syscall.SIGTERM {
				c = 143
			}
			code.Store(c)
			cancel()
		}
	}()
	return ctx, func() int {
		signal.Stop(sigs)
		close(sigs)
		cancel()
		return int(code.Load())
	}
}

// resolveDevice applies best-effort discovery to cfg, so a changed DHCP lease
// never needs a config edit: find the LP10 on the LAN and use its current
// address. find is the mDNS search (discovery.FindLP10); when it comes back
// empty, fallback (discovery.FindLP10LSSDP, the device's own UDP:1800
// responder — which answers even while its AirPlay daemon doesn't) gets one
// more window. Pinning the host (LP10_HOST) or `discover = false` skips
// both; the configured host is the fallback when nothing answers, so startup
// never blocks on a missing device.
//
// The lease can also change while lp10 runs (a power cut restarts the box and
// the router hands it another address), so the same search goes along in
// cfg.Rediscover: the tunnel worker runs it again after repeated failed dials
// and moves to the address it finds. It is left nil where discovery is
// skipped — a pinned host stays pinned.
func resolveDevice(ctx context.Context, cfg config.Config, find, fallback finder) config.Config {
	if !cfg.Discover || os.Getenv(config.HostEnv) != "" {
		return cfg
	}
	// Hint discovery with the user's custom name only: the default label is
	// not a room name, and a hint no device answers to would hold FindLP10
	// to its full timeout (it only early-exits on a hint match) — losing
	// the fast startup path for every un-configured setup.
	hint := ""
	if cfg.Name != config.DefaultName {
		hint = cfg.Name
	}
	search := func(ctx context.Context) (discovery.Device, bool) {
		dev, ok := find(ctx, hint, discoverTimeout)
		if !ok && fallback != nil && ctx.Err() == nil {
			dev, ok = fallback(ctx, hint, discoverTimeout)
		}
		return dev, ok
	}
	// The closure carries the hint: a find below rewrites cfg.Name to the
	// label ("LP10 · Living"), and a hint computed from that later would name
	// no device.
	//
	// The search takes any LP10 when no name is set. With the box off and a
	// second LP10 on the LAN it would find that one, and the keys would then
	// drive the wrong room: a find that is not the startup box is refused.
	// The MAC tells them apart. With a MAC unknown on either side (the LSSDP
	// answer has none) the name does. A find that gives neither to compare
	// passes: nothing says it is another box.
	var start discovery.Device
	sameBox := func(dev discovery.Device) bool {
		switch {
		case start.MAC != "" && dev.MAC != "":
			return strings.EqualFold(dev.MAC, start.MAC)
		case start.Name != "" && dev.Name != "":
			return strings.EqualFold(dev.Name, start.Name)
		}
		return true
	}
	cfg.Rediscover = func(ctx context.Context) (string, bool) {
		dev, ok := search(ctx)
		if !ok || !sameBox(dev) {
			return "", false
		}
		return protocol.Printable(dev.Addr()), true // stripped like the startup host below
	}
	if dev, ok := search(ctx); ok {
		start = dev
		// Addr() can fall back to the raw SRV target when no A record arrived,
		// which is as attacker-controllable as the label below — strip it the
		// same way (it reaches the diag overlay's host readout).
		cfg.Host, cfg.Discovered = protocol.Printable(dev.Addr()), true
		// Label the UI with the device's own advertised name ("LP10 · Living")
		// when the user hasn't set a custom name — so no room name is hardcoded.
		// The mDNS label is attacker-controllable and reaches the header
		// unfiltered, so control-strip it here — a raw ESC in it could
		// otherwise inject an escape sequence.
		if name := protocol.Printable(dev.Name); cfg.Name == config.DefaultName && name != "" {
			cfg.Name = config.DefaultName + " · " + name
		}
	}
	return cfg
}

// runSweep is `lp10 sweep`: discovery, then the sweep, both under ctx (the
// signal context finish closes). Its exit code is the sweep's, or the
// signal's when one arrived. A signal during discovery ends the run there: a
// sweep started on the cancelled context would print a report of nothing but
// the cancellation. A config problem is said first, before anything is
// dialled: a config.toml that was ignored means the sweep is about to scan
// the default host, or whichever box discovery finds, not the one it names.
func runSweep(ctx context.Context, finish func() int, cfg config.Config, find, fallback finder, args []string, stdout, stderr io.Writer) int {
	if cfg.Warn != "" {
		fmt.Fprintln(stderr, "lp10 sweep: "+protocol.Printable(cfg.Warn))
	}
	cfg = resolveDevice(ctx, cfg, find, fallback)
	if ctx.Err() != nil {
		return finish()
	}
	code := sweep.Main(ctx, cfg, args, stdout, stderr)
	if c := finish(); c != 0 {
		code = c
	}
	return code
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "--version", "-version", "-V":
			bi, _ := debug.ReadBuildInfo()
			fmt.Println(versionString(bi))
			return
		case "--help", "-help", "-h":
			fmt.Println(usage)
			return
		case "sweep":
			ctx, finish := signalContext()
			os.Exit(runSweep(ctx, finish, config.Load(), discovery.FindLP10, discovery.FindLP10LSSDP, os.Args[2:], os.Stdout, os.Stderr))
		}
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}

	ctx, finish := signalContext()
	cfg := resolveDevice(ctx, config.Load(), discovery.FindLP10, discovery.FindLP10LSSDP)
	if code := finish(); code != 0 {
		os.Exit(code) // interrupted during discovery: no TUI was ever up
	}

	// tui.Run handles SIGTERM/SIGHUP and Ctrl-C cooperatively and returns the
	// exit code (0 clean, 130 interrupt, 143 signal) after running teardown and
	// restoring the terminal.
	code, err := tui.Run(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "lp10: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}
