package workers

import (
	"context"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/discovery"
	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// foundAt is a search (config.Config.Rediscover) that finds the box at host.
func foundAt(host string) func(context.Context) (string, bool) {
	return func(context.Context) (string, bool) { return host, true }
}

// The search for a box that moved is due after rediscoverAfter failed dials in
// a row, then at most once every rediscoverEvery, and never for a pinned host.
func TestRediscoveryDue(t *testing.T) {
	now := time.Now()
	pinned := &rediscovery{}
	for range 10 {
		pinned.count(dialFailed)
	}
	if pinned.due(now) {
		t.Error("a pinned host (no search to run) is searched for")
	}

	r := &rediscovery{find: foundAt("x")}
	for n := 1; n < rediscoverAfter; n++ {
		if r.count(dialFailed); r.due(now) {
			t.Errorf("a search is due after %d failed dials, want none before %d", n, rediscoverAfter)
		}
	}
	if r.count(dialFailed); !r.due(now) {
		t.Fatalf("no search due after %d failed dials", rediscoverAfter)
	}
	// a dial the quit cut short is no failure and no connection
	if r.count(dialEnded); !r.due(now) || r.fails != rediscoverAfter {
		t.Errorf("a dial ended by the quit changed the count to %d", r.fails)
	}

	// once searched: not again inside the window, however many dials fail
	r.search(context.Background(), newRunControl(), protocol.NewState(), config.Config{Host: "x"}, now)
	for range 5 {
		r.count(dialFailed)
	}
	if r.due(now) || r.due(now.Add(rediscoverEvery-time.Second)) {
		t.Errorf("a second search is due inside %v of the first", rediscoverEvery)
	}
	if !r.due(now.Add(rediscoverEvery)) {
		t.Errorf("no search due %v after the last, with the dials still failing", rediscoverEvery)
	}

	// a connection ends the streak: the next search waits for three new failures
	later := now.Add(2 * rediscoverEvery)
	if r.count(dialMade); r.due(later) {
		t.Error("a search is due right after a dial that connected")
	}
	r.count(dialFailed)
	r.count(dialFailed)
	if r.due(later) {
		t.Error("a search is due after two failed dials")
	}
	if r.count(dialFailed); !r.due(later) {
		t.Error("no search due after three new failed dials")
	}
}

// LP10_TUNNEL_ADDR fixes the tunnel's address (the hermetic runs): the worker
// then holds no search at all, whatever the config carries.
func TestRediscoveryNeverWithAFixedTunnelAddress(t *testing.T) {
	cfg := config.Config{Host: "lp10.local", Rediscover: foundAt("192.168.1.57")}
	if r := newRediscovery(cfg); r.find == nil {
		t.Fatal("with discovery allowed the worker holds no search")
	}
	if r := newRediscovery(config.Config{Host: "lp10.local"}); r.find != nil {
		t.Error("a config without a search gave the worker one")
	}
	t.Setenv("LP10_TUNNEL_ADDR", "127.0.0.1:1")
	if r := newRediscovery(cfg); r.find != nil {
		t.Error("the worker holds a search with LP10_TUNNEL_ADDR set")
	}
}

// A search moves the workers only when the box answers at another address
// than the present one, and says nothing in State's note slot (it would
// render as an error line). The host the workers use follows State.
func TestRediscoverySearchMovesTheHost(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Host: "192.168.1.34"}
	st := protocol.NewState()
	control := newRunControl()
	search := func(find func(context.Context) (string, bool)) {
		(&rediscovery{find: find}).search(context.Background(), control, st, cfg, time.Now())
	}
	moved := func(what, want string) {
		t.Helper()
		host := want
		if host == "" {
			host = cfg.Host
		}
		if st.Host() != want || st.DiagnosticView().Host != want || deviceHost(st, cfg) != host ||
			tunnelAddr(st, cfg) != net.JoinHostPort(host, "2018") {
			t.Errorf("%s: State host %q (diagnostics %q), workers at %q, tunnel at %q; want %q and %q",
				what, st.Host(), st.DiagnosticView().Host, deviceHost(st, cfg), tunnelAddr(st, cfg), want, host)
		}
		if e := st.Snap().Error; e != "" {
			t.Errorf("%s: note %q, want none", what, e)
		}
	}
	search(func(context.Context) (string, bool) { return "", false })
	moved("nothing found", "")
	search(foundAt(""))
	moved("found with no address", "")
	search(foundAt("192.168.1.34"))
	moved("found where it was", "")
	search(foundAt("192.168.1.57"))
	moved("found at a new address", "192.168.1.57")
	search(foundAt("192.168.1.57"))
	moved("found there again", "192.168.1.57")
	search(func(context.Context) (string, bool) { return "", false })
	moved("then not found", "192.168.1.57")
	search(foundAt("192.168.1.34"))
	moved("back at the first address", "192.168.1.34")
}

// A search ends with stop, not only with ctx: Runtime.Close sets stop first
// and cancels ctx only after its drain window, and a quit must not wait out a
// search window behind a box that is away.
func TestRediscoverySearchEndsOnStop(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"stop", "ctx"} {
		ctx, cancel := context.WithCancel(context.Background())
		control := newRunControl()
		st := protocol.NewState()
		entered, ended := make(chan struct{}), make(chan struct{})
		r := &rediscovery{find: func(sctx context.Context) (string, bool) {
			close(entered)
			<-sctx.Done()
			return "192.168.1.57", true // an answer that raced the quit: not taken
		}}
		go func() {
			defer close(ended)
			r.search(ctx, control, st, config.Config{Host: "192.168.1.34"}, time.Now())
		}()
		<-entered
		if how == "stop" {
			control.stop.Set()
		} else {
			cancel()
		}
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("the search did not end on %s", how)
		}
		if st.Host() != "" {
			t.Errorf("a search ended by %s moved the host to %q", how, st.Host())
		}
		cancel()
	}
}

// refusing2018 skips the test unless a dial to :2018 on both loopback
// addresses fails at once: the tests below let the tunnel worker dial the
// real port there (nothing is bound), and read where it dialled off the note.
func refusing2018(t *testing.T) {
	t.Helper()
	for _, addr := range []string{"127.0.0.1:2018", "[::1]:2018"} {
		c, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
		if err == nil {
			c.Close()
			t.Skipf("something listens on %s", addr)
		}
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Skipf("a dial to %s hangs here: %v", addr, err)
		}
	}
}

// runWorker runs tunnelWorker on st for cfg until the test ends.
func runWorker(t *testing.T, st *protocol.State, cfg config.Config) *tunnelRun {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &tunnelRun{st: st, control: newRunControl(), cmds: make(chan Command), cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(r.done)
		tunnelWorker(ctx, r.control, r.st, cfg, r.cmds, "")
	}()
	t.Cleanup(func() {
		r.control.stop.Set()
		r.cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Error("the tunnel worker did not stop")
		}
	})
	return r
}

// The box got a new DHCP lease: every dial to the old address fails. After
// the third the worker runs the search — not before — and its next dial goes
// to the address the search found; the dials there fail too (nothing listens
// in a test), and no second search follows them inside the window.
func TestTunnelWorkerRediscoversAfterFailedDials(t *testing.T) {
	t.Parallel()
	refusing2018(t)
	st := protocol.NewState()
	var mu sync.Mutex
	var attemptsAtSearch []int
	r := runWorker(t, st, config.Config{Host: "127.0.0.1", Rediscover: func(context.Context) (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		attemptsAtSearch = append(attemptsAtSearch, st.Snap().Attempts)
		return "::1", true
	}})

	eventually(t, "a dial to the address the search found", 15*time.Second, func() bool {
		return strings.Contains(r.st.Snap().Error, "[::1]:2018")
	})
	if h := r.st.Host(); h != "::1" || r.st.DiagnosticView().Host != "::1" {
		t.Errorf("State host = %q (diagnostics %q), want the found address", h, r.st.DiagnosticView().Host)
	}
	// two more failed dials at the new address: still one search
	at := r.st.Snap().Attempts
	eventually(t, "two more dials", 15*time.Second, func() bool { return r.st.Snap().Attempts >= at+2 })
	mu.Lock()
	defer mu.Unlock()
	if len(attemptsAtSearch) != 1 || attemptsAtSearch[0] != rediscoverAfter {
		t.Errorf("searches ran after these dial counts: %v, want one, after dial %d", attemptsAtSearch, rediscoverAfter)
	}
}

// With the tunnel's address fixed (LP10_TUNNEL_ADDR) the worker never
// searches, however long the dials fail.
func TestTunnelWorkerNeverRediscoversAFixedAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("LP10_TUNNEL_ADDR", ln.Addr().String())
	ln.Close() // refused from here on
	var searches atomic.Int32
	r := runWorker(t, protocol.NewState(), config.Config{Host: "127.0.0.1", Rediscover: func(context.Context) (string, bool) {
		searches.Add(1)
		return "::1", true
	}})
	// the dial after the third failure: a search would have run before it
	eventually(t, "more failed dials than a search waits for", 15*time.Second, func() bool {
		return r.st.Snap().Attempts > rediscoverAfter
	})
	if n := searches.Load(); n != 0 || r.st.Host() != "" {
		t.Errorf("%d searches ran and the host moved to %q, want neither", n, r.st.Host())
	}
}

// A quit while the worker is in a search: stop alone ends the search and the
// worker, and the drain is marked done — Close has nothing to wait for.
func TestTunnelWorkerStopsDuringASearch(t *testing.T) {
	t.Parallel()
	refusing2018(t)
	entered := make(chan struct{})
	var once sync.Once
	r := runWorker(t, protocol.NewState(), config.Config{Host: "127.0.0.1", Rediscover: func(ctx context.Context) (string, bool) {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return "", false
	}})
	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("no search after the failed dials")
	}
	r.control.stop.Set() // not ctx: Close cancels it only after the drain window
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the worker sat in the search past the stop")
	}
	if !r.control.drained.IsSet() {
		t.Error("the worker ended without marking the drain done")
	}
}

// The LSSDP probe goes where the box is now: once a search has moved the
// host, the next probe asks the new address.
func TestLSSDPWorkerFollowsTheHost(t *testing.T) {
	t.Parallel()
	oldAddr, oldHits := fakeLSSDP(t, cannedLSSDP)
	newAddr, newHits := fakeLSSDP(t, cannedLSSDP)
	st := protocol.NewState()
	startLSSDP(t, st, oldAddr)
	eventually(t, "a probe of the first address", 5*time.Second, func() bool { return oldHits.Load() >= 1 })
	if newHits.Load() != 0 {
		t.Fatal("the new address was probed before the host moved")
	}
	st.SetHost(newAddr)
	seen := oldHits.Load()
	eventually(t, "a probe of the new address", lssdpDisconnected+10*time.Second, func() bool { return newHits.Load() >= 1 })
	if oldHits.Load() != seen {
		t.Errorf("the old address was probed %d more times after the host moved", oldHits.Load()-seen)
	}
}

// The ZeroConf worker holds the endpoint it found; when a search moves the
// host it must find the endpoint again at the new address, not keep asking
// the old one.
func TestZCWorkerFollowsTheHost(t *testing.T) {
	t.Parallel()
	oldSrv, _ := zcServer(t, `{"status":101,"statusString":"OK","deviceID":"old"}`)
	newSrv, _ := zcServer(t, `{"status":101,"statusString":"OK","deviceID":"new"}`)
	advert := func(host string, srvURL string) {
		ip, port, _ := net.SplitHostPort(strings.TrimPrefix(srvURL, "http://"))
		advertiseZC(t, host, func(string, net.IP) (discovery.SpotifyEndpoint, bool) {
			return discovery.SpotifyEndpoint{Host: "Living.local", Port: atoiOrZero(port), IP: net.ParseIP(ip), Matched: true}, true
		})
	}
	const oldHost, newHost = "198.51.100.40", "198.51.100.41"
	advert(oldHost, oldSrv.URL)
	advert(newHost, newSrv.URL)

	st := protocol.NewState()
	control := newRunControl()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { zcWorker(ctx, control, st, config.Config{Host: oldHost}); close(done) }()
	t.Cleanup(func() {
		control.stop.Set()
		cancel()
		<-done
	})
	device := func() string {
		if zc := st.DiagnosticView().SpotifyZC; zc != nil {
			return zc.DeviceID
		}
		return ""
	}
	eventually(t, "the engine at the first address", 10*time.Second, func() bool { return device() == "old" })
	st.SetHost(newHost)
	eventually(t, "the engine at the new address", zcDisconnected+10*time.Second, func() bool { return device() == "new" })
}
