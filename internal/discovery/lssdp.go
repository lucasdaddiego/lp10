// LSSDP — the LibreWireless "LUCI SSDP" responder on UDP 1800. Unlike mDNS
// (which the AirPlay daemon answers) this is the device's own control stack
// answering, with no auth: an M-SEARCH to the box — or to the SSDP multicast
// group — comes back as a plain "KEY:VALUE" header list (DeviceName,
// FWVERSION, State, NETMODE, USN, …). Two uses: a discovery fallback when
// mDNS is quiet, and a liveness probe that still works while the :2018
// tunnel is refusing lp10 or silent, so the "connecting…" state can say
// whether the box is there at all. It is also where the box names its
// firmware build.

package discovery

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

// lssdpPort is the device's LSSDP responder port (UDP).
const lssdpPort = 1800

const lssdpMulticast = "239.255.255.250:1800"

// msearch is the discovery datagram; the device answers any ST.
const msearch = "M-SEARCH * HTTP/1.1\r\nHOST:239.255.255.250:1800\r\nMAN:\"ssdp:discover\"\r\nMX:1\r\nST:ssdp:all\r\n\r\n"

// LSSDPInfo is one responder's header list, trimmed to the fields lp10 uses.
// Every value is attacker-controllable LAN input: callers that render them
// must control-strip (protocol.Printable) first.
type LSSDPInfo struct {
	Name    string // DeviceName
	Model   string // CAST_MODEL, e.g. LP10 — the discovery fallback pins on it
	FW      string // FWVERSION, e.g. AR241CE_8530.23.2
	State   string // State, e.g. S
	NetMode string // NETMODE, e.g. ETH0 / WLAN0
	IP      net.IP // where the reply came from
}

// maxLSSDPField bounds one header value; the real ones are short.
const maxLSSDPField = 64

// parseLSSDP decodes a reply into its fields. A reply must look like an HTTP
// status line followed by "KEY:VALUE" headers; anything else yields false.
func parseLSSDP(b []byte) (LSSDPInfo, bool) {
	var info LSSDPInfo
	seen := 0
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimRight(line, "\r")
		if i == 0 {
			if !strings.HasPrefix(line, "HTTP/1.1 200") {
				return info, false
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) > maxLSSDPField {
			// The cap counts bytes, so the cut can halve a multi-byte
			// character; ToValidUTF8 drops the partial one it leaves at the end.
			v = strings.ToValidUTF8(v[:maxLSSDPField], "")
		}
		switch strings.ToUpper(strings.TrimSpace(k)) {
		case "DEVICENAME":
			info.Name = v
		case "CAST_MODEL":
			info.Model = v
		case "FWVERSION":
			info.FW = v
		case "STATE":
			info.State = v
		case "NETMODE":
			info.NetMode = v
		default:
			continue
		}
		seen++
	}
	return info, seen > 0
}

// lssdpSends is how many times one probe sends its M-SEARCH, evenly across
// the budget left after the lookup. It is UDP, to a box on Wi-Fi: with one
// datagram, one loss read as a dead box — and cost `lp10 sweep` the firmware
// build, so the vendor was not asked at all.
const lssdpSends = 3

// ProbeLSSDP sends a unicast M-SEARCH to host (a bare host uses the LSSDP
// port; an explicit host:port is honoured, for tests) and waits for its reply,
// sending again (lssdpSends in all) while none comes. timeout is the whole
// probe's budget, a hostname's lookup included: the .local name of an absent
// box can hold the resolver for seconds, and that wait must neither outlive
// the probe nor — ctx being the runtime's — a shutdown. The first datagram
// back is the answer; false when there is none or it is garbage.
func ProbeLSSDP(ctx context.Context, host string, timeout time.Duration) (LSSDPInfo, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	h, port, err := net.SplitHostPort(host)
	if err != nil {
		h, port = host, strconv.Itoa(lssdpPort)
	}
	raddr, ok := resolveUDP4(ctx, h, port)
	if !ok {
		return LSSDPInfo{}, false
	}
	c, err := net.DialUDP("udp4", nil, raddr)
	if err != nil {
		return LSSDPInfo{}, false
	}
	defer c.Close()
	// The deadline, or the runtime cancelling ctx, closes the socket — which
	// is what unblocks the read.
	defer context.AfterFunc(ctx, func() { c.Close() })()
	start, left := time.Now(), timeout
	if d, ok := ctx.Deadline(); ok {
		left = d.Sub(start)
	}
	buf := make([]byte, 2048)
	for i := range lssdpSends {
		if _, err := c.Write([]byte(msearch)); err != nil {
			return LSSDPInfo{}, false
		}
		// each send waits its share of the budget, then the next goes out
		if err := c.SetReadDeadline(start.Add(left * time.Duration(i+1) / lssdpSends)); err != nil {
			return LSSDPInfo{}, false
		}
		n, err := c.Read(buf)
		if err == nil {
			info, ok := parseLSSDP(buf[:n])
			info.IP = raddr.IP
			return info, ok
		}
		// anything but the wait running out — a refused port, the closed
		// socket of a cancelled probe — ends it
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			return LSSDPInfo{}, false
		}
	}
	return LSSDPInfo{}, false
}

// resolveUDP4 is net.ResolveUDPAddr("udp4") under a context: an IP literal is
// used as is, a name goes through the resolver bounded by ctx.
func resolveUDP4(ctx context.Context, host, port string) (*net.UDPAddr, bool) {
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return nil, false
	}
	ip := ResolveIPv4(ctx, host)
	if ip == nil {
		return nil, false
	}
	return &net.UDPAddr{IP: ip, Port: p}, true
}

// ResolveIPv4 is host's IPv4 address: an IP literal as is (nil for an IPv6
// one), a name through the resolver bounded by ctx (a .local name goes
// through mDNS), its first IPv4 answer. nil when there is none. The one rule
// for the LSSDP probe, the ZeroConf match and the sweep.
func ResolveIPv4(ctx context.Context, host string) net.IP {
	if ip := net.ParseIP(host); ip != nil {
		return ip.To4()
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		if ip4 := a.IP.To4(); ip4 != nil {
			return ip4
		}
	}
	return nil
}

// FindLP10LSSDP is the mDNS fallback: a multicast M-SEARCH out every
// interface (like FindLP10), collecting responders until timeout, returning
// the LP10 (CAST_MODEL — other Arylic units share the firmware prefix and the
// platform, and lp10 must never drive an amp as if it were the LP10) whose
// DeviceName best matches nameHint, else the first LP10. An exact hinted
// match returns early; otherwise the window runs out so a slower named device
// isn't beaten by a faster wrong one. ctx ends the window early.
func FindLP10LSSDP(ctx context.Context, nameHint string, timeout time.Duration) (Device, bool) {
	w := lssdpWindow{hint: nameHint}
	var early Device
	out := query(ctx, lssdpMulticast, []byte(msearch), timeout, false, func(r reply) (stop bool) {
		early, stop = w.reply(r)
		return stop
	})
	switch out {
	case queryStopped:
		return early, true
	case queryTimedOut:
		return pickLSSDP(w.found, nameHint)
	}
	return Device{}, false
}

// lssdpWindow is one FindLP10LSSDP window: the name hint and the LP10s that
// have answered so far, at most maxCollected of them (see there).
type lssdpWindow struct {
	hint  string
	found []LSSDPInfo
}

// reply takes one datagram of the window. It keeps the responder when it is
// an LP10 answering from a LAN address — an off-LAN source is nothing to
// dial — and returns it, true, when it carries the hint as its name: the one
// answer that ends the window early.
func (w *lssdpWindow) reply(r reply) (Device, bool) {
	info, ok := parseLSSDP(r.data)
	if !ok || !lanScoped(r.from) || !isLP10(info) {
		return Device{}, false
	}
	info.IP = r.from
	if w.hint != "" && hintExact(info.Name, w.hint) {
		return lssdpDevice(info), true
	}
	if len(w.found) < maxCollected {
		w.found = append(w.found, info)
	}
	return Device{}, false
}

// isLP10 reports whether a responder is the LP10 itself, by its declared model.
func isLP10(info LSSDPInfo) bool {
	return strings.EqualFold(strings.TrimSpace(info.Model), "LP10")
}

func pickLSSDP(found []LSSDPInfo, hint string) (Device, bool) {
	var lp []LSSDPInfo
	for _, f := range found {
		if isLP10(f) {
			lp = append(lp, f)
		}
	}
	if len(lp) == 0 {
		return Device{}, false
	}
	if hint != "" {
		if i := bestHinted(len(lp), func(i int) string { return lp[i].Name }, hint); i >= 0 {
			return lssdpDevice(lp[i]), true
		}
	}
	return lssdpDevice(lp[0]), true
}

func lssdpDevice(info LSSDPInfo) Device {
	return Device{Name: info.Name, Model: "LP10", IP: info.IP}
}
