package discovery

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

const liveReply = "HTTP/1.1 200 OK\r\nUSN:d8f710710ad6\r\nHOST:239.255.255.250:1800\r\nVersion:LSSDP 1.0\r\nFN:1\r\nFWVERSION:AR241CE_8530.23.2\r\nCAST_FWVERSION:.\r\nCAST_TIMEZONE:\r\nCAST_MODEL:LP10\r\nPORT:7777\r\nDeviceName:Living\r\nState:S\r\nNETMODE:ETH0\r\nSPEAKERTYPE:Wireless Speaker\r\nTCPPORT:2020\r\nWIFIBAND:ETH\r\nSOURCE_LIST:LS8::01000030\r\nMRAMode:DDMS\r\n\r\n"

func TestParseLSSDP(t *testing.T) {
	info, ok := parseLSSDP([]byte(liveReply))
	if !ok || info.Name != "Living" || info.FW != "AR241CE_8530.23.2" || info.State != "S" ||
		info.NetMode != "ETH0" || info.Model != "LP10" {
		t.Errorf("parsed %+v ok=%v", info, ok)
	}
	if _, ok := parseLSSDP([]byte("NOTIFY * HTTP/1.1\r\nNT:upnp:rootdevice\r\n")); ok {
		t.Error("a NOTIFY is not an answer")
	}
	if _, ok := parseLSSDP([]byte("HTTP/1.1 200 OK\r\n\r\n")); ok {
		t.Error("an answer with no known fields is rejected")
	}
	if _, ok := parseLSSDP(nil); ok {
		t.Error("empty input")
	}
	long, _ := parseLSSDP([]byte("HTTP/1.1 200 OK\r\ndevicename: " + string(make([]byte, 300)) + "\r\n"))
	if len(long.Name) > maxLSSDPField {
		t.Errorf("field not bounded: %d", len(long.Name))
	}
	if !isLP10(info) || isLP10(LSSDPInfo{FW: "AR241CE_8530.23.2", Model: "A50"}) {
		t.Error("isLP10 should key off CAST_MODEL, not the firmware prefix other Arylic units share")
	}
}

// The field cap counts bytes, so it can land inside a multi-byte character: the
// cut must not leave half of one at the end of the value.
func TestParseLSSDPCapKeepsValidUTF8(t *testing.T) {
	head := strings.Repeat("a", maxLSSDPField-1)
	info, ok := parseLSSDP([]byte("HTTP/1.1 200 OK\r\nDeviceName:" + head + "ü\r\nCAST_MODEL:LP10\r\n")) // ü straddles the cap
	if !ok || info.Name != head {
		t.Errorf("Name = %q (valid UTF-8: %v), want the %d bytes before the split character",
			info.Name, utf8.ValidString(info.Name), len(head))
	}
}

func TestProbeLSSDPAgainstLoopback(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	defer c.Close()
	go func() {
		buf := make([]byte, 1024)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n > 0 {
				c.WriteToUDP([]byte(liveReply), from)
			}
		}
	}()
	ctx := context.Background()
	info, ok := ProbeLSSDP(ctx, c.LocalAddr().String(), 2*time.Second)
	if !ok || info.Name != "Living" || !info.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Errorf("probe = %+v ok=%v", info, ok)
	}
	// a hostname goes through the resolver (localhost: hosts file, no network)
	_, port, _ := net.SplitHostPort(c.LocalAddr().String())
	if info, ok := ProbeLSSDP(ctx, "localhost:"+port, 2*time.Second); !ok || info.Name != "Living" {
		t.Errorf("probe by name = %+v ok=%v", info, ok)
	}
	// an unanswered probe times out false (a port nothing listens on)
	dead, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	addr := dead.LocalAddr().String()
	dead.Close()
	if _, ok := ProbeLSSDP(ctx, addr, 300*time.Millisecond); ok {
		t.Error("a dead port must not answer")
	}
	if _, ok := ProbeLSSDP(ctx, "not a host", 100*time.Millisecond); ok {
		t.Error("an unresolvable host must not answer")
	}
	for _, bad := range []string{"127.0.0.1:x", "127.0.0.1:0", "[::1]:1800"} {
		if _, ok := ProbeLSSDP(ctx, bad, 100*time.Millisecond); ok {
			t.Errorf("%q must not probe", bad)
		}
	}
}

// The probe's wait is bounded by its own budget and by the caller's context:
// a runtime shutdown mid-probe must not sit out the read (nor, for a name, the
// resolver). A silent listener keeps the socket open so the read really blocks.
func TestProbeLSSDPHonoursContextAndBudget(t *testing.T) {
	silent, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	defer silent.Close()
	addr := silent.LocalAddr().String()

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	if _, ok := ProbeLSSDP(ctx, addr, 10*time.Second); ok {
		t.Error("a cancelled probe must not report the box alive")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("cancel took %v to unblock the probe", el)
	}

	start = time.Now()
	if _, ok := ProbeLSSDP(context.Background(), addr, 200*time.Millisecond); ok {
		t.Error("a silent box must not report alive")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("budget took %v to unblock the probe", el)
	}
}

func TestPickLSSDP(t *testing.T) {
	a := LSSDPInfo{Name: "Den", Model: "LP10", FW: "AR241CE_1", IP: net.IPv4(10, 0, 0, 1)}
	b := LSSDPInfo{Name: "Living", Model: "LP10", FW: "AR241CE_2", IP: net.IPv4(10, 0, 0, 2)}
	room := LSSDPInfo{Name: "Living Room", Model: "LP10", FW: "AR241CE_2", IP: net.IPv4(10, 0, 0, 3)}
	amp := LSSDPInfo{Name: "Amp", Model: "A50", FW: "AR241CE_3", IP: net.IPv4(10, 0, 0, 4)} // same family, not the box
	other := LSSDPInfo{Name: "TV", FW: "1.0"}
	if d, ok := pickLSSDP([]LSSDPInfo{other, amp, a, b}, "liv"); !ok || d.Name != "Living" || d.Model != "LP10" {
		t.Errorf("hinted pick = %+v ok=%v", d, ok)
	}
	if d, ok := pickLSSDP([]LSSDPInfo{other, amp, a, b}, ""); !ok || d.Name != "Den" {
		t.Errorf("unhinted pick = %+v ok=%v", d, ok)
	}
	if d, ok := pickLSSDP([]LSSDPInfo{other, a}, "kitchen"); !ok || d.Name != "Den" {
		t.Errorf("unmatched hint falls back to the first LP10: %+v ok=%v", d, ok)
	}
	if _, ok := pickLSSDP([]LSSDPInfo{other, amp}, ""); ok {
		t.Error("a responder that is not an LP10 — another Arylic unit included — is never picked")
	}
	// the hint names the longer of two related names: exact beats contained
	if d, ok := pickLSSDP([]LSSDPInfo{b, room}, "Living Room"); !ok || d.Name != "Living Room" {
		t.Errorf("exact name must win over a contained one: %+v", d)
	}
	if d, ok := pickLSSDP([]LSSDPInfo{room, b}, "LP10 · Living"); !ok || d.Name != "Living" {
		t.Errorf("a label carrying the name picks that name: %+v", d)
	}
}

// One lost datagram is not a dead box: the probe sends its M-SEARCH again
// inside the budget. The responder here drops the first one, as Wi-Fi does;
// a single-shot probe read that as "no answer", and `lp10 sweep` then had no
// build to ask the vendor about.
func TestProbeLSSDPSendsAgainAfterALoss(t *testing.T) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	defer c.Close()
	var seen atomic.Int32
	go func() {
		buf := make([]byte, 1024)
		for {
			_, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if seen.Add(1) > 1 {
				c.WriteToUDP([]byte(liveReply), from)
			}
		}
	}()
	start := time.Now()
	info, ok := ProbeLSSDP(context.Background(), c.LocalAddr().String(), 3*time.Second)
	if !ok || info.FW != "AR241CE_8530.23.2" {
		t.Fatalf("probe after one lost datagram = %+v ok=%v (%d datagrams seen)", info, ok, seen.Load())
	}
	if n := seen.Load(); n != 2 {
		t.Errorf("%d datagrams sent, want 2: the answer to the second ends the probe", n)
	}
	if el := time.Since(start); el < 900*time.Millisecond || el > 2500*time.Millisecond {
		t.Errorf("answered after %v: the second send belongs a third of the way into the 3 s budget", el)
	}
	// a box that never answers gets lssdpSends datagrams, and the budget still holds
	seen.Store(-100)
	start = time.Now()
	if _, ok := ProbeLSSDP(context.Background(), c.LocalAddr().String(), 300*time.Millisecond); ok {
		t.Error("a silent box answered")
	}
	if el := time.Since(start); el > 2*time.Second {
		t.Errorf("a silent probe took %v of a 300 ms budget", el)
	}
	// the last one may still be on its way to the responder's read
	for wait := time.Now().Add(2 * time.Second); seen.Load()+100 < lssdpSends && time.Now().Before(wait); {
		time.Sleep(5 * time.Millisecond)
	}
	if n := seen.Load() + 100; n != lssdpSends {
		t.Errorf("a silent box got %d datagrams, want %d", n, lssdpSends)
	}
}

// The fallback's window, reply by reply, with no socket: FindLP10LSSDP itself
// multicasts out of the real interfaces (never loopback), so what it does with
// an answer is checked here. Only an LP10 answering from a LAN address is
// kept; only the one carrying the hint as its name ends the window early; and
// a flood of responders stops being kept at the bound.
func TestLSSDPWindow(t *testing.T) {
	answer := func(name, model string) []byte {
		return []byte("HTTP/1.1 200 OK\r\nDeviceName:" + name + "\r\nCAST_MODEL:" + model + "\r\nFWVERSION:AR241CP_8747.29.2\r\n\r\n")
	}
	lan := func(d byte) net.IP { return net.IPv4(192, 168, 1, d).To4() }
	w := lssdpWindow{hint: "Living Room"}
	for _, r := range []reply{
		{from: lan(2), data: []byte("NOTIFY * HTTP/1.1\r\nNT:upnp:rootdevice\r\n")}, // not an answer
		{from: lan(3), data: answer("Living Room", "A50")},                          // the name, on an amp
		{from: net.IPv4(203, 0, 113, 9).To4(), data: answer("Living Room", "LP10")}, // off the LAN
		{from: net.IPv4(127, 0, 0, 1).To4(), data: answer("Living Room", "LP10")},   // this machine
		{data: answer("Living Room", "LP10")},                                       // no source at all
		{from: lan(4), data: answer("Living", "LP10")},                              // an LP10, a partial match
		{from: net.IPv4(169, 254, 7, 7).To4(), data: answer("Den", "lp10")},         // direct-cabled
	} {
		if d, stop := w.reply(r); stop {
			t.Fatalf("the window ended early on %+v (from %v)", d, r.from)
		}
	}
	if len(w.found) != 2 || w.found[0].Name != "Living" || !w.found[0].IP.Equal(lan(4)) || w.found[1].Name != "Den" {
		t.Fatalf("kept %+v, want the two LP10s on the LAN", w.found)
	}
	// at the timeout the best of what was kept is the pick
	if d, ok := pickLSSDP(w.found, w.hint); !ok || d.Name != "Living" || d.Addr() != "192.168.1.4" {
		t.Errorf("timeout pick = %+v %v, want Living at 192.168.1.4", d, ok)
	}
	// the named one ends the window, with its source as the address
	d, stop := w.reply(reply{from: lan(5), data: answer("living room", "LP10")})
	if !stop || d.Name != "living room" || d.Model != "LP10" || d.Addr() != "192.168.1.5" {
		t.Errorf("the hinted LP10 = %+v stop=%v, want an early exit at 192.168.1.5", d, stop)
	}
	// unhinted, nothing ends the window: the first LP10 is taken at the timeout
	w = lssdpWindow{}
	if _, stop := w.reply(reply{from: lan(4), data: answer("Living", "LP10")}); stop || len(w.found) != 1 {
		t.Errorf("an unhinted window: stop=%v, kept %+v", stop, w.found)
	}
	for i := range 3 * maxCollected {
		w.reply(reply{from: net.IPv4(10, 0, byte(i>>8), byte(i)).To4(), data: answer(fmt.Sprintf("flood%d", i), "LP10")})
	}
	if len(w.found) != maxCollected || w.found[0].Name != "Living" {
		t.Errorf("a flood kept %d responders (bound %d), first %q", len(w.found), maxCollected, w.found[0].Name)
	}
}
