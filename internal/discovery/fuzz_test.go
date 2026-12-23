// Hostile-input fuzzing for the raw mDNS message parser: replies arrive as
// unauthenticated UDP from anything on the LAN (or a spoofed responder), so
// parsePacket must never panic and must keep its output bounded by the
// arithmetic the wire format allows. The parsed records are then run through
// the collector/selection path and the Spotify endpoint assembly with the same
// no-panic expectation.

package discovery

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func fuzzSeedPacket() []byte {
	b := newPkt(4)
	inst := "AABBCCDDEEFF@Living." + service
	b.addPTR(service, inst)
	b.addSRV(inst, 7000, "Living.local")
	b.addTXT(inst, "am=LP10", "tp=UDP")
	b.addA("Living.local", "192.168.1.13")
	return b.buf
}

func FuzzParsePacket(f *testing.F) {
	f.Add(fuzzSeedPacket())
	f.Add(spotifyPkt("Living", "Living.local", "192.168.0.13", 9095))
	// an instance label that lower-casing grows (each invalid byte becomes a
	// 3-byte U+FFFD): the name cut once indexed past the end of the original
	f.Add(spotifyPkt(strings.Repeat("\xff", 15), "x.local", "192.168.0.13", 9095))
	f.Add(buildQuery(service))
	// self-referential compression pointer at the first answer name
	f.Add(append(append([]byte(nil), 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0), 0xC0, 12, 0, 12, 0, 1, 0, 0, 0, 0, 0, 0))
	f.Add([]byte{0, 0, 0, 0, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) // huge counts, no data
	f.Fuzz(func(t *testing.T, data []byte) {
		recs, ok := parsePacket(data)
		if !ok {
			if recs != nil {
				t.Fatal("failed parse still returned records")
			}
			return
		}
		// each record consumes at least 11 wire bytes (1-byte root name + 10-byte
		// fixed header), so the record count is bounded by the packet size
		if len(recs) > len(data)/11+1 {
			t.Fatalf("%d records from a %d-byte packet", len(recs), len(data))
		}
		for _, r := range recs {
			// a decompressed name is bounded by RFC 1035's 255 bytes, however
			// many pointers it was reached through
			if len(r.name) > 255 {
				t.Fatalf("name past the 255-byte cap: %d bytes from a %d-byte packet", len(r.name), len(data))
			}
			if len(r.target) > 255 {
				t.Fatalf("target past the 255-byte cap: %d bytes from a %d-byte packet", len(r.target), len(data))
			}
			if r.typ == typeA && r.ip != nil && r.ip.To4() == nil {
				t.Fatalf("A record produced a non-IPv4 address: %v", r.ip)
			}
			var txtTotal int
			for _, s := range r.txt {
				txtTotal += len(s)
			}
			if txtTotal > len(data) {
				t.Fatalf("TXT strings exceed packet size: %d > %d", txtTotal, len(data))
			}
		}
		// the collector and selection must digest whatever parsed without panicking
		col := newCollector()
		col.add(recs)
		ds := col.devices()
		_, _ = pickLP10(ds, "Living")
		_, _ = pickLP10(ds, "")
		for _, d := range ds {
			_ = d.Addr()
		}
		// and so must the Spotify endpoint assembly, which cuts names out of
		// the same records
		eps := spotifyEndpoints(recs)
		_, _ = pickSpotify(eps, "Living.local", nil)
		for _, e := range eps {
			_ = e.Addr()
		}
	})
}

// An LSSDP reply is one unauthenticated datagram: whatever it holds, the
// parse must not panic, every field stays within its bound, and a field the
// cap cut is still valid UTF-8 when the reply was.
func FuzzParseLSSDP(f *testing.F) {
	f.Add([]byte(liveReply))
	f.Add([]byte("HTTP/1.1 200 OK\r\nDeviceName:" + strings.Repeat("ü", 100) + "\r\ncast_model : LP10\r\n"))
	f.Add([]byte("HTTP/1.1 200\n:\n::\nState\nNETMODE:\xff\xfe"))
	f.Add([]byte("NOTIFY * HTTP/1.1\r\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		info, ok := parseLSSDP(data)
		for _, v := range []string{info.Name, info.Model, info.FW, info.State, info.NetMode} {
			if !ok && v != "" {
				t.Fatalf("a non-answer left a field behind: %+v", info)
			}
			if len(v) > maxLSSDPField {
				t.Fatalf("a %d-byte field, bound %d", len(v), maxLSSDPField)
			}
			if utf8.Valid(data) && !utf8.ValidString(v) {
				t.Fatalf("a field cut inside a character: %q", v)
			}
		}
		if info.IP != nil {
			t.Fatalf("the parse set an address: %v", info.IP)
		}
		_ = isLP10(info)
		_, _ = pickLSSDP([]LSSDPInfo{info}, info.Name)
	})
}

// A getInfo body is whatever the host at the advertised port sends. No
// panic; what comes out is control-stripped, capped, and has a status in
// range — the strings go to the terminal and the sweep's baseline.
func FuzzParseSpotifyZC(f *testing.F) {
	f.Add([]byte(`{"version":"2.9.0","libraryVersion":"3.203.239-g1d6bd565","status":101,"statusString":"OK","activeUser":"","remoteName":"Living","deviceID":"5efc"}`))
	f.Add([]byte(`{"status":101,"activeUser":"lu\u001b[31mcas","remoteName":"` + strings.Repeat("x", 200) + `"}`))
	f.Add([]byte(`{"status":1e9,"version":["2.9.0"],"deviceID":{"a":null}}`))
	f.Add([]byte(`[[[[[[`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		info, ok := parseSpotifyZC(data)
		if !ok {
			if info != (SpotifyZCInfo{}) {
				t.Fatalf("a refused body left fields behind: %+v", info)
			}
			return
		}
		if info.Status < 0 || info.Status >= 1e6 {
			t.Fatalf("status %d out of range", info.Status)
		}
		if info.Status == 0 && info.StatusString == "" && info.Version == "" {
			t.Fatal("an answer with neither a status nor a version")
		}
		for _, v := range []string{info.StatusString, info.ActiveUser, info.LibraryVersion, info.Version, info.RemoteName, info.DeviceID} {
			if utf8.RuneCountInString(v) > maxZCField {
				t.Fatalf("a %d-rune field, bound %d", utf8.RuneCountInString(v), maxZCField)
			}
			if strings.ContainsFunc(v, unicode.IsControl) {
				t.Fatalf("a control character got through: %q", v)
			}
		}
	})
}
