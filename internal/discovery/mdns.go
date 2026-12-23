// Package discovery finds the LP10 on the LAN with a one-shot multicast-DNS
// query — no dependency, and nothing bound to :5353 (which the OS responder
// already owns). The query sets the unicast-response (QU) bit, so responders
// reply straight to our ephemeral port; we never join the multicast group.
//
// The device's AirPlay daemon advertises _raop._tcp with the model in the TXT
// (am=LP10) and "<MAC>@<FriendlyName>" as the instance, so one query yields the
// fingerprint that distinguishes our LP10 from other speakers, plus the SRV
// target (its .local host) and the A record (its current IP).
package discovery

import (
	"cmp"
	"context"
	"encoding/binary"
	"net"
	"slices"
	"strings"
	"time"
)

const (
	mdnsAddr  = "224.0.0.251:5353"
	service   = "_raop._tcp.local" // RAOP: TXT am=<model>, instance <MAC>@<name>
	modelLP10 = "LP10"

	typeA   uint16 = 1
	typePTR uint16 = 12
	typeTXT uint16 = 16
	typeSRV uint16 = 33

	classQU uint16 = 0x8000 // unicast-response-requested, OR'd into the question class
)

// Device is a discovered LinkPlay/Arylic endpoint.
type Device struct {
	Name  string // friendly name (after the first '@' in the RAOP instance), e.g. "Living"
	Model string // TXT am= value, e.g. "LP10"
	MAC   string // before the first '@' in the instance, e.g. "AABBCCDDEEFF"
	Host  string // SRV target (.local host), e.g. "Living.local"
	IP    net.IP // the IPv4 A record to dial (see dialable), when a LAN one arrived
}

// lanScoped reports whether discovery may hand ip out as a device's address:
// a private (RFC 1918, ULA) or link-local one. An mDNS A record and an LSSDP
// reply's source are the responder's to choose — a rogue responder on a
// shared LAN advertising am=LP10 with a public address would otherwise send
// the TUI's :2018 dial, and `lp10 sweep`'s connect scan of every port, to a
// third party. Loopback is out for the same reason: it would turn that scan
// on the user's own machine, and no box answers from there.
func lanScoped(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// dialable picks the address to dial among a responder's A records: the first
// LAN address that is not link-local, else the first link-local one, else nil.
// The LP10 can advertise a self-assigned 169.254 address ahead of its DHCP
// one, and a host with no link-scoped route sends that to its gateway, where
// the dial times out. Link-local still counts when it is all there is: a
// direct-cabled box has nothing else.
func dialable(ips []net.IP) net.IP {
	var linkLocal net.IP
	for _, ip := range ips {
		switch {
		case !lanScoped(ip):
		case !ip.IsLinkLocalUnicast():
			return ip
		case linkLocal == nil:
			linkLocal = ip
		}
	}
	return linkLocal
}

// Addr is the address to connect to: the IP when known, else the .local host
// (which the OS resolver handles on macOS). FindLP10 only returns a device
// with an IP.
func (d Device) Addr() string {
	if len(d.IP) > 0 {
		return d.IP.String()
	}
	return strings.TrimSuffix(d.Host, ".")
}

// FindLP10 sends mDNS queries and watches for replies up to timeout, returning
// the LP10 whose friendly name best matches nameHint (see hintScore), or the
// sole/first LP10 otherwise. It returns early the moment a fully-resolved
// candidate (with an IP) arrives that carries the hint as its name — an
// unhinted search accepts any LP10, but a non-matching or partially matching
// device never short-circuits a hinted one, since the named device may simply
// be slower to answer. So a present device is usually found in well under
// 100ms; absence — or a hinted name that nothing on the LAN answers to — costs
// the full timeout, after which the non-matching devices come back into play
// as the fallback. ctx ends the window early (a Ctrl-C during startup).
//
// The query goes out EVERY up, multicast-capable interface (openQuerySockets),
// so a device living on a non-default NIC of a multi-homed Mac is not missed,
// and is retransmitted within the window (mDNS is lossy UDP).
func FindLP10(ctx context.Context, nameHint string, timeout time.Duration) (Device, bool) {
	col := newCollector()
	var early Device
	out := query(ctx, mdnsAddr, buildQuery(service), timeout, true, func(r reply) bool {
		recs, ok := parsePacket(r.data)
		if !ok {
			return false
		}
		col.add(recs)
		// Early exit only on a candidate that carries the hint as its name:
		// with several LP10s on the LAN the named one may answer later, and
		// neither pickLP10's first-device fallback nor a partial match
		// ("Living" for "Living Room") may let a faster wrong device hijack
		// the race. Unhinted, any complete LP10 wins.
		if d, ok := pickLP10(col.devices(), nameHint); ok && len(d.IP) > 0 &&
			(nameHint == "" || hintExact(d.Name, nameHint)) {
			early = d
			return true
		}
		return false
	})
	switch out {
	case queryStopped:
		return early, true
	case queryTimedOut:
		return pickLP10(col.devices(), nameHint) // timed out: accept a non-matching name too
	}
	return Device{}, false
}

// openQuerySockets opens one UDP socket per up, non-loopback, multicast-capable
// interface, each bound to that interface's IPv4 address so the query egresses
// that specific NIC (the kernel picks the multicast egress interface from the
// bound source address). It falls back to a single INADDR_ANY socket — the OS
// default multicast route, the original behaviour — when no interface address is
// usable, so discovery never regresses.
func openQuerySockets() []*net.UDPConn {
	var conns []*net.UDPConn
	ifaces, _ := net.Interfaces()
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagLoopback != 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			ip4 := ip.To4()
			if ip4 == nil || ip4.IsLoopback() {
				// IPv4 only, loopback out. Link-local (169.254) stays IN: mDNS is
				// defined for it, and a direct-cabled LP10 with self-assigned
				// addresses lives exactly there — it was never queried while any
				// routable NIC existed.
				continue
			}
			if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ip4, Port: 0}); err == nil {
				conns = append(conns, c)
				break // the first bindable IPv4 on this interface is enough
			}
			// An interface can carry multiple IPv4 addresses. If the first is
			// stale/unbindable, try the next instead of silently discarding the
			// whole interface.
		}
	}
	if len(conns) == 0 {
		if c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0}); err == nil {
			conns = append(conns, c)
		}
	}
	return conns
}

// ---- selection --------------------------------------------------------------

func pickLP10(ds []Device, nameHint string) (Device, bool) {
	var lp []Device
	for _, d := range ds {
		// An address is required, and devices() sets one only when it is on
		// the LAN. A host with no A record is not enough: the SRV target is
		// the responder's to choose, and the OS resolver would dial whatever
		// that name resolves to.
		if strings.EqualFold(d.Model, modelLP10) && len(d.IP) > 0 {
			lp = append(lp, d)
		}
	}
	if len(lp) == 0 {
		return Device{}, false
	}
	// stable order so an unhinted pick among several LP10s is deterministic
	slices.SortFunc(lp, func(a, b Device) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.MAC, b.MAC))
	})
	if nameHint != "" {
		if i := bestHinted(len(lp), func(i int) string { return lp[i].Name }, nameHint); i >= 0 {
			return lp[i], true
		}
	}
	return lp[0], true
}

// ---- record collection ------------------------------------------------------

// collector is what one query window has learnt about one service, record by
// record: each reply updates it, and the finders read devices() or
// endpoints() off it — nothing keeps the records themselves.
type collector struct {
	service   string               // the service browsed: its PTRs name the instances
	instances map[string]string    // canonical PTR target -> original spelling
	srv       map[string]srvTarget // canonical instance -> SRV target
	model     map[string]string    // canonical instance -> TXT am= value
	a         map[string][]net.IP  // canonical host -> A records, in arrival order
}

// srvTarget is an SRV record's host and port.
type srvTarget struct {
	host string
	port uint16
}

// One window keeps at most maxCollected instances, SRV targets, models and
// hosts, and maxHostAddrs addresses of one host; what arrives past that is
// dropped. Replies are unauthenticated LAN input and each one is followed by
// a pass over everything kept: unbounded, a flood of answers made every reply
// cost more than the last and grew the sweep's 6 s Spotify window to some
// 230 MiB (measured in process, 2026-12-23). A LAN has a handful of speakers,
// each with an address or two.
const (
	maxCollected = 256
	maxHostAddrs = 8
)

// newCollector collects the RAOP service, the one FindLP10 browses.
func newCollector() *collector { return newServiceCollector(service) }

func newServiceCollector(svc string) *collector {
	return &collector{
		service:   svc,
		instances: map[string]string{},
		srv:       map[string]srvTarget{},
		model:     map[string]string{},
		a:         map[string][]net.IP{},
	}
}

// room reports whether m may take key: it holds it already, or is not full.
func room[V any](m map[string]V, key string) bool {
	_, held := m[key]
	return held || len(m) < maxCollected
}

// dnsKey canonicalizes a DNS name for joins. DNS names are case-insensitive,
// and responders are allowed to vary case (or a trailing root dot) between the
// PTR target and the SRV/TXT owner. Treating the wire spellings as map keys
// verbatim could leave a complete reply looking unresolved.
func dnsKey(name string) string {
	return strings.ToLower(strings.TrimSuffix(name, "."))
}

// instanceLabel is an instance's own label: the PTR target with the service
// type cut off its end, in the advertised spelling. The suffix is compared
// case-insensitively and cut by its length, never at an index found in a
// lower-cased copy: lower-casing does not keep byte lengths (an invalid byte
// becomes a 3-byte U+FFFD, the 3-byte Kelvin sign a 1-byte 'k'), so such an
// index can run past the end of the original — a panic on one hostile answer —
// or cut a real name short. A target that does not end in the service comes
// back whole.
func instanceLabel(inst, svc string) string {
	label := strings.TrimSuffix(inst, ".")
	suffix := "." + svc
	if len(label) >= len(suffix) && strings.EqualFold(label[len(label)-len(suffix):], suffix) {
		return label[:len(label)-len(suffix)]
	}
	return label
}

func (c *collector) add(recs []rr) {
	for _, r := range recs {
		switch r.typ {
		case typePTR:
			if strings.EqualFold(strings.TrimSuffix(r.name, "."), c.service) && r.target != "" {
				key := dnsKey(r.target)
				if _, exists := c.instances[key]; !exists && room(c.instances, key) {
					c.instances[key] = r.target
				}
			}
		case typeSRV:
			if key := dnsKey(r.name); r.target != "" && room(c.srv, key) {
				c.srv[key] = srvTarget{r.target, r.port}
			}
		case typeTXT:
			// am= (the model) is the one key read, so the one kept
			key := dnsKey(r.name)
			for _, kv := range r.txt {
				if k, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(k, "am") && room(c.model, key) {
					c.model[key] = v
				}
			}
		case typeA:
			// each address once: the box answers every resend with the same
			// ones. A full host still takes a LAN address in place of one no
			// dial would use (dialable), so such addresses cannot keep the
			// real one out. They are kept until then: a host that names only
			// those is dropped whole, which a host with no address is not.
			ip, key := r.ip.To4(), dnsKey(r.name)
			if ip == nil || !room(c.a, key) || slices.ContainsFunc(c.a[key], ip.Equal) {
				break
			}
			if len(c.a[key]) < maxHostAddrs {
				c.a[key] = append(c.a[key], ip)
			} else if i := slices.IndexFunc(c.a[key], func(a net.IP) bool { return !lanScoped(a) }); i >= 0 && lanScoped(ip) {
				c.a[key][i] = ip
			}
		}
	}
}

func (c *collector) devices() []Device {
	var ds []Device
	for key, inst := range c.instances {
		// "<MAC>@<name>", in the advertised case. The MAC is hex and never
		// holds an '@', but the user-chosen name can ("Kids@Home"), so the
		// split is at the first one.
		mac, name, _ := strings.Cut(instanceLabel(inst, c.service), "@")
		d := Device{Name: name, MAC: mac, Model: c.model[key]}
		if s, ok := c.srv[key]; ok {
			d.Host = s.host
			ips := c.a[dnsKey(s.host)]
			if ip := dialable(ips); ip != nil {
				d.IP = ip
			} else if len(ips) > 0 {
				// every address the responder claims is off this LAN: not
				// a device to dial — not by its .local name either, which
				// the OS resolver would ask the same responder about
				d.Host = ""
			}
		}
		ds = append(ds, d)
	}
	return ds
}

// ---- DNS wire format --------------------------------------------------------

type rr struct {
	name   string
	typ    uint16
	target string   // PTR/SRV target name
	port   uint16   // SRV port
	txt    []string // TXT strings
	ip     net.IP   // A address
}

func be16(b []byte, i int) uint16 { return binary.BigEndian.Uint16(b[i:]) }

func encodeName(name string) []byte {
	var b []byte
	for lbl := range strings.SplitSeq(strings.TrimSuffix(name, "."), ".") {
		if lbl == "" || len(lbl) > 63 { // 63 = max DNS label; a longer one would corrupt the length byte
			continue
		}
		b = append(b, byte(len(lbl)))
		b = append(b, lbl...)
	}
	return append(b, 0)
}

// buildQuery is a one-question PTR query for name: the only record type the
// two browsers ask for.
func buildQuery(name string) []byte {
	msg := make([]byte, 12) // header: id=0, flags=0, counts=0…
	msg[5] = 1              // QDCOUNT = 1
	msg = append(msg, encodeName(name)...)
	msg = binary.BigEndian.AppendUint16(msg, typePTR)
	return binary.BigEndian.AppendUint16(msg, classQU|1) // QCLASS: QU | IN
}

// parseName decodes a (possibly compressed) name starting at off, returning the
// dotted name and the offset of the byte after the name in the wire stream.
func parseName(msg []byte, off int) (string, int, bool) {
	var sb strings.Builder
	next, jumped, jumps := -1, false, 0
	for {
		if off < 0 || off >= len(msg) {
			return "", 0, false
		}
		l := int(msg[off])
		switch {
		case l == 0:
			off++
			if !jumped {
				next = off
			}
			return sb.String(), next, true
		case l&0xC0 == 0xC0: // compression pointer
			if off+1 >= len(msg) {
				return "", 0, false
			}
			if !jumped {
				next = off + 2
			}
			jumped = true
			if jumps++; jumps > 64 {
				return "", 0, false
			}
			off = (l&0x3F)<<8 | int(msg[off+1])
		case l&0xC0 != 0:
			// 01xxxxxx and 10xxxxxx are reserved DNS label forms, not literal
			// lengths. Reject them instead of interpreting 0x40..0xbf as a
			// giant label and potentially accepting malformed packets.
			return "", 0, false
		default:
			off++
			if off+l > len(msg) {
				return "", 0, false
			}
			// RFC 1035 caps a name at 255 bytes. Without the cap, pointers into
			// overlapping label framings let one 2-byte record name expand to
			// tens of KB, and a hostile reply cost hundreds of MB per window.
			if sb.Len()+l+1 > 255 {
				return "", 0, false
			}
			if sb.Len() > 0 {
				sb.WriteByte('.')
			}
			sb.Write(msg[off : off+l])
			off += l
		}
	}
}

func parseTXT(rd []byte) []string {
	var out []string
	for i := 0; i < len(rd); {
		l := int(rd[i])
		i++
		if i+l > len(rd) {
			break
		}
		out = append(out, string(rd[i:i+l]))
		i += l
	}
	return out
}

// parsePacket extracts the resource records (PTR/SRV/TXT/A) from one mDNS
// message, across the answer, authority, and additional sections.
func parsePacket(msg []byte) ([]rr, bool) {
	if len(msg) < 12 {
		return nil, false
	}
	qd, an, ns, ar := int(be16(msg, 4)), int(be16(msg, 6)), int(be16(msg, 8)), int(be16(msg, 10))
	off := 12
	for range qd { // skip questions
		_, no, ok := parseName(msg, off)
		if !ok {
			return nil, false
		}
		off = no + 4 // QTYPE + QCLASS
		if off > len(msg) {
			return nil, false
		}
	}
	var out []rr
	for i := 0; i < an+ns+ar; i++ {
		name, no, ok := parseName(msg, off)
		if !ok || no+10 > len(msg) {
			return nil, false
		}
		typ := be16(msg, no)
		rdlen := int(be16(msg, no+8))
		rdStart := no + 10
		if rdStart+rdlen > len(msg) {
			return nil, false
		}
		r := rr{name: name, typ: typ}
		switch typ {
		case typePTR:
			if target, end, ok := parseName(msg, rdStart); ok && end <= rdStart+rdlen {
				r.target = target
			}
		case typeSRV:
			if rdlen >= 7 { // priority(2) weight(2) port(2) target
				if target, end, ok := parseName(msg, rdStart+6); ok && end <= rdStart+rdlen {
					r.target = target
					r.port = be16(msg, rdStart+4)
				}
			}
		case typeTXT:
			r.txt = parseTXT(msg[rdStart : rdStart+rdlen])
		case typeA:
			if rdlen == 4 {
				r.ip = net.IPv4(msg[rdStart], msg[rdStart+1], msg[rdStart+2], msg[rdStart+3])
			}
		}
		out = append(out, r)
		off = rdStart + rdlen
	}
	return out, true
}
