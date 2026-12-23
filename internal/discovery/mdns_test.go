package discovery

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// pktBuilder assembles a DNS message with name compression (repeated suffixes
// become 0xC0 pointers), so the round-trip test exercises the same decompression
// the real device's responder relies on.
type pktBuilder struct {
	buf  []byte
	offs map[string]int
}

func newPkt(ancount int) *pktBuilder {
	b := &pktBuilder{offs: map[string]int{}}
	b.buf = make([]byte, 12)
	b.buf[6], b.buf[7] = byte(ancount>>8), byte(ancount) // ANCOUNT
	return b
}

func (b *pktBuilder) name(n string) {
	n = strings.TrimSuffix(n, ".")
	for n != "" {
		if off, ok := b.offs[n]; ok {
			b.buf = append(b.buf, 0xC0|byte(off>>8), byte(off))
			return
		}
		if len(b.buf) < 0x3FFF {
			b.offs[n] = len(b.buf)
		}
		lbl := n
		if i := strings.IndexByte(n, '.'); i >= 0 {
			lbl, n = n[:i], n[i+1:]
		} else {
			n = ""
		}
		b.buf = append(b.buf, byte(len(lbl)))
		b.buf = append(b.buf, lbl...)
	}
	b.buf = append(b.buf, 0)
}

// rrHeader writes owner/type/class/ttl and a placeholder rdlength, returning the
// index to patch once the rdata is appended.
func (b *pktBuilder) rrHeader(owner string, typ uint16) int {
	b.name(owner)
	b.buf = append(b.buf, byte(typ>>8), byte(typ), 0x80, 0x01, 0, 0, 0, 0) // type, class(cache-flush|IN), ttl=0
	at := len(b.buf)
	b.buf = append(b.buf, 0, 0) // rdlength placeholder
	return at
}

func (b *pktBuilder) patchLen(at int) {
	n := len(b.buf) - at - 2
	b.buf[at], b.buf[at+1] = byte(n>>8), byte(n)
}

func (b *pktBuilder) addPTR(owner, target string) {
	at := b.rrHeader(owner, typePTR)
	b.name(target)
	b.patchLen(at)
}

func (b *pktBuilder) addSRV(owner string, port uint16, target string) {
	at := b.rrHeader(owner, typeSRV)
	b.buf = append(b.buf, 0, 0, 0, 0, byte(port>>8), byte(port)) // priority, weight, port
	b.name(target)
	b.patchLen(at)
}

func (b *pktBuilder) addTXT(owner string, kvs ...string) {
	at := b.rrHeader(owner, typeTXT)
	for _, kv := range kvs {
		b.buf = append(b.buf, byte(len(kv)))
		b.buf = append(b.buf, kv...)
	}
	b.patchLen(at)
}

func (b *pktBuilder) addA(owner string, ip string) {
	at := b.rrHeader(owner, typeA)
	b.buf = append(b.buf, net.ParseIP(ip).To4()...)
	b.patchLen(at)
}

func TestParseNameCompression(t *testing.T) {
	// "local" at offset 12, then "Living" + pointer-to-local at 18.
	msg := make([]byte, 12)
	msg = append(msg, 5, 'l', 'o', 'c', 'a', 'l', 0) // local. at 12
	start := len(msg)
	msg = append(msg, 6, 'L', 'i', 'v', 'i', 'n', 'g', 0xC0, 12) // Living + ->local
	got, next, ok := parseName(msg, start)
	if !ok || got != "Living.local" {
		t.Fatalf("parseName = %q, %v; want Living.local", got, ok)
	}
	if next != start+9 { // 1+6 label bytes + 2 pointer bytes
		t.Errorf("next = %d, want %d", next, start+9)
	}
	// a pointer that loops must be rejected, not hang
	loop := []byte{0xC0, 0x00}
	if _, _, ok := parseName(loop, 0); ok {
		t.Error("self-referential pointer should fail")
	}
	// Reserved 01xxxxxx/10xxxxxx label forms must not be accepted as a
	// 64/128-byte literal label.
	reserved := append([]byte{0x40}, bytes.Repeat([]byte{'a'}, 64)...)
	reserved = append(reserved, 0)
	if _, _, ok := parseName(reserved, 0); ok {
		t.Error("reserved DNS label form should fail")
	}
	for _, c := range []struct {
		desc string
		msg  []byte
		off  int
	}{
		{"label length overruns the buffer", []byte{2, 'a'}, 0},
		{"unterminated label fills the buffer", []byte{1, 'a'}, 0},
		{"compression pointer missing its second byte", []byte{0xC0}, 0},
		{"start offset already past the end", []byte{0}, 5},
	} {
		if got, _, ok := parseName(c.msg, c.off); ok {
			t.Errorf("%s: parseName returned %q, ok=true; want failure", c.desc, got)
		}
	}
}

// A TXT string whose length byte overruns the rdata is dropped at the break;
// the strings before it are kept.
func TestParseTXTTruncated(t *testing.T) {
	if got := parseTXT([]byte{1, 'x', 5, 'a'}); len(got) != 1 || got[0] != "x" {
		t.Fatalf("parseTXT = %v, want [x]", got)
	}
	if got := parseTXT([]byte{9}); len(got) != 0 {
		t.Errorf("parseTXT(overrun) = %v, want empty", got)
	}
}

func TestParsePacketAndDevices(t *testing.T) {
	const inst = "AABBCCDDEEFF@Living._raop._tcp.local"
	b := newPkt(4)
	b.addPTR(service, inst)
	b.addSRV(inst, 7000, "Living.local")
	b.addTXT(inst, "cn=0,1", "am=LP10", "fv=p20.AR241CE_8530.23")
	b.addA("Living.local", "192.168.1.40")

	recs, ok := parsePacket(b.buf)
	if !ok {
		t.Fatal("parsePacket failed on a well-formed message")
	}
	col := newCollector()
	col.add(recs)
	ds := col.devices()
	if len(ds) != 1 {
		t.Fatalf("devices = %+v, want 1", ds)
	}
	d := ds[0]
	if d.Name != "Living" || d.Model != "LP10" || d.MAC != "AABBCCDDEEFF" ||
		d.Host != "Living.local" || d.Addr() != "192.168.1.40" {
		t.Errorf("device = %+v", d)
	}
}

func TestCollectorJoinsDNSNamesCaseInsensitively(t *testing.T) {
	const inst = "AABBCCDDEEFF@Living._raop._tcp.local."
	c := newCollector()
	c.add([]rr{
		{name: strings.ToUpper(service), typ: typePTR, target: inst},
		{name: strings.ToLower(inst), typ: typeSRV, target: "Living.LOCAL."},
		{name: strings.ToUpper(inst), typ: typeTXT, txt: []string{"am=LP10"}},
		{name: "living.local", typ: typeA, ip: net.IPv4(192, 168, 1, 40)},
	})
	ds := c.devices()
	if len(ds) != 1 {
		t.Fatalf("devices = %+v, want one case-insensitively joined device", ds)
	}
	d := ds[0]
	if d.Name != "Living" || d.Model != "LP10" || d.Host != "Living.LOCAL." || d.Addr() != "192.168.1.40" {
		t.Errorf("device = %+v", d)
	}
}

// The RAOP instance is "<MAC>@<name>": the MAC is hex and never holds an '@',
// but the user-chosen name can, so the split is at the first one. At the last
// one, "Kids@Home" came out as MAC "AABBCCDDEEFF@Kids", name "Home".
func TestCollectorKeepsAnAtSignInTheName(t *testing.T) {
	const inst = "AABBCCDDEEFF@Kids@Home." + service
	b := newPkt(4)
	b.addPTR(service, inst)
	b.addSRV(inst, 7000, "Kids.local")
	b.addTXT(inst, "am=LP10")
	b.addA("Kids.local", "192.168.1.13")
	recs, ok := parsePacket(b.buf)
	if !ok {
		t.Fatal("parsePacket rejected the packet")
	}
	c := newCollector()
	c.add(recs)
	if ds := c.devices(); len(ds) != 1 || ds[0].Name != "Kids@Home" || ds[0].MAC != "AABBCCDDEEFF" {
		t.Errorf("devices = %+v, want Name %q MAC %q", ds, "Kids@Home", "AABBCCDDEEFF")
	}
}

func TestCollectorIgnoresMalformedABeforeValidAddress(t *testing.T) {
	const inst = "AABB@Living._raop._tcp.local"
	c := newCollector()
	c.add([]rr{
		{name: service, typ: typePTR, target: inst},
		{name: inst, typ: typeSRV, target: "Living.local"},
		{name: inst, typ: typeTXT, txt: []string{"am=LP10"}},
		{name: "Living.local", typ: typeA}, // malformed A must not poison the first slot
		{name: "Living.local", typ: typeA, ip: net.IPv4(10, 0, 0, 9)},
	})
	ds := c.devices()
	if len(ds) != 1 || ds[0].Addr() != "10.0.0.9" {
		t.Errorf("devices = %+v, want valid A address after malformed record", ds)
	}
}

// A packet cut anywhere a field should be is rejected whole, never a panic:
// inside the header, a question name or its type/class, an answer's header,
// or rdata that claims more bytes than follow.
func TestParsePacketRejectsMalformed(t *testing.T) {
	header := func(qd, an int) []byte {
		h := make([]byte, 12)
		h[5], h[7] = byte(qd), byte(an)
		return h
	}
	b := newPkt(1)
	b.addSRV("x.local", 7000, "Living.local")
	cases := map[string][]byte{
		"short header":              make([]byte, 11),
		"cut inside the answer":     b.buf[:len(b.buf)-1],
		"cut inside the owner name": b.buf[:14],
		"question name overruns":    append(header(1, 0), 0x05),
		"question type cut":         append(header(1, 0), 0x00),
		"answer header cut":         append(header(0, 1), 0x00),
		"rdata past the end":        append(header(0, 1), 0x00, byte(typeA>>8), byte(typeA), 0x80, 0x01, 0, 0, 0, 0, 0, 4, 1, 2),
	}
	for name, msg := range cases {
		if _, ok := parsePacket(msg); ok {
			t.Errorf("%s: parsePacket reported ok", name)
		}
	}
}

// SRV rdata shorter than its fixed fields and A rdata that is not 4 bytes
// are skipped, not fatal: the device keeps its TXT model, gains no host and
// no address.
func TestParsePacketSkipsShortSRVandA(t *testing.T) {
	const inst = "AABB@Short._raop._tcp.local"
	b := newPkt(4)
	b.addPTR(service, inst)
	atSRV := b.rrHeader(inst, typeSRV)
	b.buf = append(b.buf, 0, 0, 0, 0) // priority+weight only: rdlen 4 (<7)
	b.patchLen(atSRV)
	b.addTXT(inst, "am=LP10")
	atA := b.rrHeader("Short.local", typeA)
	b.buf = append(b.buf, 1, 2, 3) // rdlen 3 (!=4)
	b.patchLen(atA)
	recs, ok := parsePacket(b.buf)
	if !ok {
		t.Fatal("a packet with short SRV/A records should still parse")
	}
	col := newCollector()
	col.add(recs)
	ds := col.devices()
	if len(ds) != 1 || ds[0].Model != "LP10" || ds[0].Host != "" || ds[0].IP != nil {
		t.Errorf("devices = %+v, want one LP10 with neither host nor IP", ds)
	}
}

func TestPickLP10(t *testing.T) {
	living := Device{Name: "Living", Model: "LP10", MAC: "AA", IP: net.IPv4(192, 168, 0, 40)}
	kitchen := Device{Name: "Kitchen", Model: "LP10", MAC: "BB", IP: net.IPv4(192, 168, 0, 41)}
	other := Device{Name: "Living Room", Model: "A31", MAC: "CC", IP: net.IPv4(192, 168, 0, 42)}

	if _, ok := pickLP10([]Device{other}, ""); ok {
		t.Error("a non-LP10 model must not be picked")
	}
	// name hint disambiguates among several LP10s
	if d, ok := pickLP10([]Device{kitchen, living, other}, "LP10 · Living"); !ok || d.Name != "Living" {
		t.Errorf("hinted pick = %+v, %v; want Living", d, ok)
	}
	// no hint → deterministic (alphabetical) pick, regardless of input order
	d1, _ := pickLP10([]Device{kitchen, living}, "")
	d2, _ := pickLP10([]Device{living, kitchen}, "")
	if d1.Name != "Kitchen" || d2.Name != "Kitchen" {
		t.Errorf("unhinted picks = %q / %q, want deterministic Kitchen", d1.Name, d2.Name)
	}
	// a host-only candidate (no LAN A record) is not a device to dial: the
	// SRV target is the responder's to choose
	hostOnly := Device{Name: "Living", Model: "LP10", Host: "Living.local"}
	if d, ok := pickLP10([]Device{hostOnly}, ""); ok {
		t.Errorf("host-only pick = %+v, want none", d)
	}
	// an empty-name LP10 must not hijack a hint: strings.Contains(x, "") is
	// always true
	anon := Device{Name: "", Model: "LP10", MAC: "00", IP: net.IPv4(192, 168, 0, 43)}
	if d, ok := pickLP10([]Device{anon, living}, "Living"); !ok || d.Name != "Living" {
		t.Errorf("empty-name device hijacked the hint match: got %+v", d)
	}
}

// covResponders joins the mDNS group on every multicast-capable IPv4
// interface so that, whichever interface a query egresses, a listener
// receives the loopback copy. Nil when no such interface or bind is available
// (a sandboxed or offline runner): the responder path is then not exercised.
func covResponders() []*net.UDPConn {
	group := &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var conns []*net.UDPConn
	for i := range ifs {
		ifi := &ifs[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 || ifi.Flags&net.FlagLoopback != 0 {
			continue
		}
		hasV4 := false
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil {
				hasV4 = true
				break
			}
		}
		if !hasV4 {
			continue
		}
		if lc, err := net.ListenMulticastUDP("udp4", ifi, group); err == nil {
			conns = append(conns, lc)
		}
	}
	return conns
}

// A hinted search must not early-exit on the first complete LP10 that answers
// when that device is not the hinted one: with several LP10s on the LAN, the
// named device may answer later and must still win. Regression for the
// faster-wrong-device race — falling back to the first device is only for the
// timeout path, when the named device never answered at all. Best-effort like
// the other responder tests: a degraded multicast environment skips, not fails.
func TestFindLP10HintedWaitsForNamedDevice(t *testing.T) {
	listeners := covResponders()
	if len(listeners) == 0 {
		t.Skip("no multicast-capable interface available; responder path skipped")
	}
	defer func() {
		for _, lc := range listeners {
			lc.Close()
		}
	}()

	mk := func(mac, name, ip string) []byte {
		inst := mac + "@" + name + "." + service
		b := newPkt(4)
		b.addPTR(service, inst)
		b.addSRV(inst, 7000, name+".local")
		b.addTXT(inst, "am=LP10", "cn=0,1")
		b.addA(name+".local", ip)
		return append([]byte(nil), b.buf...)
	}
	// The wrong device answers every query instantly; the hinted one ~120ms
	// later — comfortably inside the window, so only a premature early exit
	// (the regression) can pick CovWrong before the timeout.
	wrong := mk("C0FFEE00AAAA", "CovWrong", "192.168.213.88")
	target := mk("C0FFEE00BBBB", "CovTarget", "192.168.213.89")

	var wg sync.WaitGroup
	for _, lc := range listeners {
		_ = lc.SetReadDeadline(time.Now().Add(5 * time.Second))
		wg.Go(func() {
			buf := make([]byte, 2048)
			for {
				n, src, err := lc.ReadFromUDP(buf)
				if err != nil {
					return // closed or deadline → stop
				}
				if n > 0 {
					_, _ = lc.WriteToUDP(wrong, src)
					time.AfterFunc(120*time.Millisecond, func() { _, _ = lc.WriteToUDP(target, src) })
				}
			}
		})
	}

	start := time.Now()
	d, ok := FindLP10(context.Background(), "CovTarget", 3*time.Second)
	elapsed := time.Since(start)

	for _, lc := range listeners {
		lc.Close()
	}
	wg.Wait()

	if !ok {
		t.Skip("no reply made it back (degraded multicast); the race is not exercisable here")
	}
	// The regression assert: an early exit — well before the timeout — may only
	// be the hinted device. At the timeout the fallback legitimately picks over
	// whatever arrived (CovWrong included, or a real LP10 on the LAN).
	if elapsed < 2*time.Second && d.Name != "CovTarget" {
		t.Fatalf("hinted search early-exited on %q after %v; only the named device may short-circuit", d.Name, elapsed)
	}
	if d.Name == "CovTarget" && len(d.IP) == 0 {
		t.Errorf("named device returned without its IP: %+v", d)
	}
}

func TestBuildQueryShape(t *testing.T) {
	q := buildQuery(service)
	if be16(q, 4) != 1 { // QDCOUNT
		t.Errorf("QDCOUNT = %d, want 1", be16(q, 4))
	}
	// trailing question: QTYPE=PTR, QCLASS = QU|IN
	if be16(q, len(q)-4) != typePTR {
		t.Errorf("qtype = %d, want PTR", be16(q, len(q)-4))
	}
	if be16(q, len(q)-2) != classQU|1 {
		t.Errorf("qclass = %#x, want QU|IN", be16(q, len(q)-2))
	}
}

// A name longer than RFC 1035's 255 bytes is rejected: overlapping label
// framings reached through pointers used to expand one record name to tens
// of KB, and a hostile reply cost hundreds of MB per discovery window.
func TestParseNameCapsTotalLength(t *testing.T) {
	label := func(n int) []byte { return append([]byte{byte(n)}, []byte(strings.Repeat("a", n))...) }
	var long []byte
	for range 5 {
		long = append(long, label(63)...)
	}
	long = append(long, 0)
	if _, _, ok := parseName(long, 0); ok {
		t.Error("a 320-byte name was accepted")
	}
	var fits []byte
	for range 3 {
		fits = append(fits, label(63)...)
	}
	fits = append(append(fits, label(60)...), 0)
	if name, _, ok := parseName(fits, 0); !ok || len(name) != 63*3+3+60 {
		t.Errorf("a 252-byte name was rejected: ok=%v len=%d", ok, len(name))
	}
}

// An A record is the responder's claim, not where its packet came from: a
// rogue responder advertising am=LP10 with a public address must not point
// the TUI's dial, or the sweep's scan of every port, at a third party. Such a
// device is dropped whole — its .local name would resolve to the same claim.
func TestCollectorAcceptsLANAddressesOnly(t *testing.T) {
	const inst = "AABB@Living._raop._tcp.local"
	base := []rr{
		{name: service, typ: typePTR, target: inst},
		{name: inst, typ: typeSRV, target: "Living.local"},
		{name: inst, typ: typeTXT, txt: []string{"am=LP10"}},
	}
	c := newCollector()
	c.add(append(base, rr{name: "Living.local", typ: typeA, ip: net.IPv4(203, 0, 113, 9)}))
	ds := c.devices()
	if len(ds) != 1 || ds[0].IP != nil || ds[0].Host != "" {
		t.Errorf("a public A record: devices = %+v, want neither an IP nor a host", ds)
	}
	if _, ok := pickLP10(ds, ""); ok {
		t.Error("a device with a public address only was picked")
	}
	// nor is this machine: a loopback A record is no box either
	c = newCollector()
	c.add(append(base, rr{name: "Living.local", typ: typeA, ip: net.IPv4(127, 0, 0, 1)}))
	if d, ok := pickLP10(c.devices(), ""); ok {
		t.Errorf("a device with a loopback address was picked: %+v", d)
	}
	// no A record at all: the SRV target alone (any name, on any network) is
	// not an address either
	c = newCollector()
	c.add([]rr{
		{name: service, typ: typePTR, target: inst},
		{name: inst, typ: typeSRV, target: "host.example.com"},
		{name: inst, typ: typeTXT, txt: []string{"am=LP10"}},
	})
	if d, ok := pickLP10(c.devices(), ""); ok {
		t.Errorf("a device with an SRV name and no A record was picked: %+v", d)
	}
	// addresses no dial would use do not fill the host's quota: the real one
	// still counts after more of them than a host may keep
	c = newCollector()
	flood := append([]rr(nil), base...)
	for i := range maxHostAddrs + 1 {
		flood = append(flood, rr{name: "Living.local", typ: typeA, ip: net.IPv4(203, 0, 113, byte(i+1))})
	}
	c.add(append(flood, rr{name: "Living.local", typ: typeA, ip: net.IPv4(192, 168, 1, 40)}))
	if d, ok := pickLP10(c.devices(), ""); !ok || d.Addr() != "192.168.1.40" {
		t.Errorf("a LAN address after %d public ones = %+v %v, want it picked", maxHostAddrs+1, d, ok)
	}
	// a routable LAN address wins over a link-local one, whatever the order:
	// the box advertises its 169.254 address first (seen live 2026-12-23)
	public := rr{name: "Living.local", typ: typeA, ip: net.IPv4(203, 0, 113, 9)}
	linkLocal := rr{name: "Living.local", typ: typeA, ip: net.IPv4(169, 254, 7, 7)}
	lan := rr{name: "Living.local", typ: typeA, ip: net.IPv4(192, 168, 1, 40)}
	for _, tc := range []struct {
		name string
		a    []rr
		want string
	}{
		{"link-local first", []rr{public, linkLocal, lan}, "192.168.1.40"},
		{"link-local last", []rr{lan, linkLocal}, "192.168.1.40"},
		{"link-local only", []rr{public, linkLocal}, "169.254.7.7"},
	} {
		c = newCollector()
		c.add(base)
		c.add(tc.a)
		if ds := c.devices(); len(ds) != 1 || ds[0].Addr() != tc.want || ds[0].Host != "Living.local" {
			t.Errorf("%s: devices = %+v, want %s", tc.name, ds, tc.want)
		}
	}
}

func TestLanScoped(t *testing.T) {
	for ip, want := range map[string]bool{
		"192.168.1.40": true, "169.254.7.7": true, "fd12::1": true, "fe80::1": true,
		"203.0.113.9": false, "2001:db8::1": false, "224.0.0.251": false, "0.0.0.0": false,
		// loopback: a responder claiming it would turn the sweep's scan of
		// every port on the user's own machine
		"127.0.0.1": false, "::1": false,
	} {
		if got := lanScoped(net.ParseIP(ip)); got != want {
			t.Errorf("lanScoped(%s) = %v, want %v", ip, got, want)
		}
	}
	if lanScoped(nil) {
		t.Error("lanScoped(nil) = true")
	}
}
