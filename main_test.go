package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/discovery"
)

// resolveDevice carries main's only logic — the discovery gate, the hint rule,
// and the host/label rewrite — exercised here with a faked finder so no real
// mDNS query leaves the test.
func TestResolveDevice(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	living := discovery.Device{Name: "Living", Model: "LP10", IP: net.IPv4(192, 168, 1, 40)}
	base := config.Config{Host: "lp10.local", Name: config.DefaultName, Discover: true}

	// Default name: discovery runs UNHINTED (the generic label is not a room
	// name and must not defeat the early exit), and a found device rewrites the
	// host and augments the UI label with its advertised name.
	var gotHint string
	found := func(_ context.Context, hint string, _ time.Duration) (discovery.Device, bool) {
		gotHint = hint
		return living, true
	}
	cfg := resolveDevice(context.Background(), base, found, nil)
	if gotHint != "" {
		t.Errorf("default name should discover unhinted, got hint %q", gotHint)
	}
	if cfg.Host != "192.168.1.40" || !cfg.Discovered || cfg.Name != "LP10 · Living" {
		t.Errorf("found device should rewrite host and label: %+v", cfg)
	}

	// A custom name IS the hint, and stays the label even after a find.
	custom := base
	custom.Name = "Bedroom"
	cfg = resolveDevice(context.Background(), custom, found, nil)
	if gotHint != "Bedroom" {
		t.Errorf("custom name should hint discovery, got %q", gotHint)
	}
	if cfg.Name != "Bedroom" || cfg.Host != "192.168.1.40" {
		t.Errorf("custom name must survive a find: %+v", cfg)
	}

	// Nothing found: the configured host stays the fallback, untouched.
	notFound := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		return discovery.Device{}, false
	}
	if cfg = resolveDevice(context.Background(), base, notFound, nil); cfg.Host != "lp10.local" || cfg.Discovered || cfg.Name != config.DefaultName {
		t.Errorf("a miss must leave cfg untouched: %+v", cfg)
	}

	// Both skip gates: a pinned LP10_HOST and discover=false must not probe at all.
	probed := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		t.Error("discovery ran despite a skip gate")
		return discovery.Device{}, false
	}
	t.Setenv(config.HostEnv, "10.0.0.9")
	resolveDevice(context.Background(), base, probed, nil)
	t.Setenv(config.HostEnv, "")
	off := base
	off.Discover = false
	resolveDevice(context.Background(), off, probed, nil)

	// A hostile advertised name or host carrying escape bytes is control-stripped
	// before it composes the header label or the diag overlay's host readout
	// (mDNS labels and SRV targets are attacker-controllable): the ESC/BEL that
	// would start an OSC sequence are removed.
	evil := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		return discovery.Device{Name: "Den\x1b]8;;http://evil\x07x", Model: "LP10", Host: "own\x1b]0;x\x07ed.local."}, true
	}
	if cfg = resolveDevice(context.Background(), base, evil, nil); cfg.Name != "LP10 · Den]8;;http://evilx" || cfg.Host != "own]0;xed.local" {
		t.Errorf("device name and host must strip the ESC/BEL, got %q %q", cfg.Name, cfg.Host)
	}
}

// With the box off, an unhinted search can find a second LP10. A find whose
// MAC is not the startup one's is refused; the same MAC at a new address, or
// an answer with no MAC, passes.
func TestRediscoverRefusesAnotherBox(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	found := discovery.Device{Name: "Living", Model: "LP10", MAC: "AABBCCDDEEFF", IP: net.IPv4(192, 168, 1, 40)}
	mdns := func(context.Context, string, time.Duration) (discovery.Device, bool) { return found, true }
	cfg := resolveDevice(context.Background(), config.Config{Host: "lp10.local", Name: config.DefaultName, Discover: true}, mdns, nil)

	found = discovery.Device{Name: "Kitchen", Model: "LP10", MAC: "112233445566", IP: net.IPv4(192, 168, 1, 77)}
	if host, ok := cfg.Rediscover(context.Background()); ok || host != "" {
		t.Errorf("another box = %q %v, want it refused", host, ok)
	}
	found = discovery.Device{Name: "Living", Model: "LP10", MAC: "aabbccddeeff", IP: net.IPv4(192, 168, 1, 57)}
	if host, ok := cfg.Rediscover(context.Background()); !ok || host != "192.168.1.57" {
		t.Errorf("the same box at a new address = %q %v, want it taken", host, ok)
	}
	found = discovery.Device{Name: "Living", IP: net.IPv4(192, 168, 1, 58)}
	if host, ok := cfg.Rediscover(context.Background()); !ok || host != "192.168.1.58" {
		t.Errorf("an answer with no MAC and the same name = %q %v, want it taken", host, ok)
	}
	// the LSSDP answer has no MAC: the name is what is left to tell by
	found = discovery.Device{Name: "Kitchen", IP: net.IPv4(192, 168, 1, 77)}
	if host, ok := cfg.Rediscover(context.Background()); ok || host != "" {
		t.Errorf("another box with no MAC = %q %v, want it refused", host, ok)
	}
	found = discovery.Device{IP: net.IPv4(192, 168, 1, 59)}
	if host, ok := cfg.Rediscover(context.Background()); !ok || host != "192.168.1.59" {
		t.Errorf("an answer with nothing to compare = %q %v, want it taken", host, ok)
	}
}

// resolveDevice hands the search on in cfg.Rediscover, for the tunnel worker
// to run again when the box stops answering at its address (a new DHCP
// lease): the same finder chain with the hint of the startup search — carried,
// because a find rewrites cfg.Name to a label no device answers to — and the
// address stripped like the startup one. Where discovery is skipped there is
// no search to hand on: a pinned host stays pinned.
func TestResolveDeviceCarriesTheSearch(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	base := config.Config{Host: "lp10.local", Name: config.DefaultName, Discover: true}
	at := net.IPv4(192, 168, 1, 40)
	var hints []string
	mdns := func(_ context.Context, hint string, _ time.Duration) (discovery.Device, bool) {
		hints = append(hints, hint)
		if at == nil {
			return discovery.Device{}, false
		}
		return discovery.Device{Name: "Living", Model: "LP10", IP: at}, true
	}
	lssdpCalls := 0
	lssdp := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		lssdpCalls++
		return discovery.Device{Name: "Living", Host: "own\x1b]0;x\x07ed.local."}, true
	}

	// default name: unhinted at startup, and unhinted again later, though the
	// label is "LP10 · Living" by then
	cfg := resolveDevice(context.Background(), base, mdns, lssdp)
	if cfg.Rediscover == nil || cfg.Name != "LP10 · Living" {
		t.Fatalf("after discovery: search %v, name %q", cfg.Rediscover != nil, cfg.Name)
	}
	at = net.IPv4(192, 168, 1, 57) // the new lease
	if host, ok := cfg.Rediscover(context.Background()); !ok || host != "192.168.1.57" {
		t.Errorf("the search again = %q %v, want the new address", host, ok)
	}
	if len(hints) != 2 || hints[0] != "" || hints[1] != "" || lssdpCalls != 0 {
		t.Errorf("hints %q, %d LSSDP searches; want both mDNS searches unhinted and no fallback on a hit", hints, lssdpCalls)
	}
	// mDNS quiet: the LSSDP fallback, its host control-stripped
	at = nil
	if host, ok := cfg.Rediscover(context.Background()); !ok || host != "own]0;xed.local" || lssdpCalls != 1 {
		t.Errorf("mDNS quiet: %q %v after %d LSSDP searches, want the fallback's host, stripped", host, ok, lssdpCalls)
	}
	// a search the quit ended finds nothing, and the fallback gets no window
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	quiet := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		return discovery.Device{}, false
	}
	lssdpCalls = 0
	if host, ok := resolveDevice(context.Background(), base, quiet, lssdp).Rediscover(cancelled); ok || host != "" || lssdpCalls != 1 {
		// one call: the startup search's own fallback, on the live context
		t.Errorf("cancelled search = %q %v (%d LSSDP searches), want nothing and no fallback window", host, ok, lssdpCalls)
	}

	// a custom name is the hint, at startup and later
	hints, at = nil, net.IPv4(192, 168, 1, 40)
	custom := base
	custom.Name = "Bedroom"
	cfg = resolveDevice(context.Background(), custom, mdns, nil)
	cfg.Rediscover(context.Background())
	if len(hints) != 2 || hints[0] != "Bedroom" || hints[1] != "Bedroom" {
		t.Errorf("hints %q, want the custom name both times", hints)
	}

	// nothing found at startup: the configured host stays, and the search is
	// still handed on (the box may come up later, at another address)
	if cfg = resolveDevice(context.Background(), base, quiet, nil); cfg.Host != "lp10.local" || cfg.Rediscover == nil {
		t.Errorf("a miss at startup: host %q, search %v", cfg.Host, cfg.Rediscover != nil)
	}
	if host, ok := cfg.Rediscover(context.Background()); ok || host != "" {
		t.Errorf("a miss again = %q %v", host, ok)
	}

	// pinned: no search at all
	off := base
	off.Discover = false
	if cfg = resolveDevice(context.Background(), off, mdns, lssdp); cfg.Rediscover != nil {
		t.Error("discover=false handed a search on")
	}
	t.Setenv(config.HostEnv, "10.0.0.9")
	if cfg = resolveDevice(context.Background(), base, mdns, lssdp); cfg.Rediscover != nil {
		t.Error("a pinned LP10_HOST handed a search on")
	}
}

// The LSSDP fallback runs only when mDNS came back empty, and its answer is
// used exactly like an mDNS one; a hit on mDNS never consults it.
func TestResolveDeviceLSSDPFallback(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	base := config.Config{Host: "lp10.local", Name: config.DefaultName, Discover: true}
	notFound := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		return discovery.Device{}, false
	}
	calls := 0
	viaLSSDP := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		calls++
		return discovery.Device{Name: "Living", IP: net.IPv4(192, 168, 0, 13)}, true
	}
	cfg := resolveDevice(context.Background(), base, notFound, viaLSSDP)
	if cfg.Host != "192.168.0.13" || !cfg.Discovered || cfg.Name != "LP10 · Living" || calls != 1 {
		t.Errorf("fallback result = %+v (calls %d)", cfg, calls)
	}
	viaMDNS := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		return discovery.Device{Name: "Den", IP: net.IPv4(10, 0, 0, 2)}, true
	}
	calls = 0
	if cfg := resolveDevice(context.Background(), base, viaMDNS, viaLSSDP); cfg.Host != "10.0.0.2" || calls != 0 {
		t.Errorf("mDNS hit must not consult LSSDP: %+v (calls %d)", cfg, calls)
	}
}

// A signal during the discovery window ends it at once and carries the shell's
// code for that signal out of main; nothing arriving reports 0.
func TestSignalContextEndsDiscoveryWindow(t *testing.T) {
	ctx, finish := signalContext()
	if code := finish(); code != 0 || ctx.Err() == nil {
		t.Fatalf("quiet window: code %d, ctx err %v", code, ctx.Err())
	}
	ctx, finish = signalContext()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("SIGTERM did not end the window")
	}
	if code := finish(); code != 143 {
		t.Errorf("code = %d, want 143", code)
	}
	// and resolveDevice leaves the config alone once the window is gone
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	calls := 0
	quiet := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		calls++
		return discovery.Device{}, false
	}
	base := config.Config{Host: "lp10.local", Name: config.DefaultName, Discover: true}
	if cfg := resolveDevice(cancelled, base, quiet, quiet); cfg.Host != "lp10.local" || calls != 1 {
		t.Errorf("cancelled window: cfg %+v calls %d (the fallback must not get a window of its own)", cfg, calls)
	}
}

// Ctrl-C during the sweep's discovery window ends the run there, with the
// signal's code: a sweep on the cancelled context would print a report that
// holds nothing but the cancellation.
func TestRunSweepInterruptedDuringDiscovery(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	t.Setenv("LP10_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interrupted := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		cancel() // the Ctrl-C lands mid-search
		return discovery.Device{}, false
	}
	cfg := config.Config{Host: "192.0.2.13", Name: config.DefaultName, Discover: true}
	var stdout, stderr bytes.Buffer
	code := runSweep(ctx, func() int { return 130 }, cfg, interrupted, interrupted, nil, &stdout, &stderr)
	if code != 130 || stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("exit %d, stdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}
}

// A config problem reaches the sweep's stderr before discovery starts: with
// config.toml ignored the sweep scans every port of the default host, or of
// whichever box answers, and the TUI's startup notice is not there to say so.
func TestRunSweepSaysTheConfigWarning(t *testing.T) {
	t.Setenv(config.HostEnv, "")
	t.Setenv("LP10_STATE_DIR", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stdout, stderr bytes.Buffer
	warnedFirst := false
	interrupted := func(context.Context, string, time.Duration) (discovery.Device, bool) {
		warnedFirst = strings.Contains(stderr.String(), "config.toml ignored")
		cancel() // end the run here: the sweep itself is not under test
		return discovery.Device{}, false
	}
	cfg := config.Config{Host: "192.0.2.13", Name: config.DefaultName, Discover: true, Warn: "config.toml ignored: toml: line 1: \x1b[2Jbroken"}
	runSweep(ctx, func() int { return 130 }, cfg, interrupted, interrupted, nil, &stdout, &stderr)
	if want := "lp10 sweep: config.toml ignored: toml: line 1: [2Jbroken\n"; stderr.String() != want || !warnedFirst || stdout.Len() != 0 {
		t.Errorf("stderr = %q (before discovery: %v), stdout = %q; want %q", stderr.String(), warnedFirst, stdout.String(), want)
	}
}
