// Hostile-input fuzzing for what the sweep parses off the box: the UPnP
// description (an HTTP body from whatever answers on dmr's port) and the
// :2018 tunnel's frames (a TCP stream from whatever accepted the connect).
// Neither may panic, and what comes out is bounded and control-stripped: it
// goes to the terminal and into the baseline.

package sweep

import (
	"bytes"
	"maps"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"
)

// bounded reports whether s is a device string as clip leaves one: at most
// maxField runes and the cut's mark, no control character.
func bounded(s string) bool {
	return utf8.RuneCountInString(s) <= maxField+1 && !strings.ContainsFunc(s, unicode.IsControl)
}

func FuzzParseUPnP(f *testing.F) {
	f.Add([]byte(upnpXML))
	f.Add([]byte(strings.Replace(upnpXML, "<friendlyName>Living", "<friendlyName>Living\u202e[31m\u2028"+strings.Repeat("y", 300), 1)))
	f.Add([]byte(`<root><device><friendlyName>x`))
	f.Add([]byte(`<html><device><friendlyName>x</friendlyName></device></html>`))
	f.Add([]byte(`<root>` + strings.Repeat(`<device><deviceList>`, 40) + `<device><serviceList><service><serviceType>urn:x:service:S:1</serviceType></service></serviceList></device>`))
	f.Fuzz(func(t *testing.T, data []byte) {
		u := parseUPnP(data)
		if !u.OK {
			if u.Err == "" || u.FriendlyName != "" || u.ModelName != "" || u.Services != nil {
				t.Fatalf("a refused description: %+v", u)
			}
			return
		}
		if u.Err != "" || (u.FriendlyName == "" && u.ModelName == "" && len(u.Services) == 0) {
			t.Fatalf("an empty or failed description passed as read: %+v", u)
		}
		for _, v := range append([]string{u.FriendlyName, u.Manufacturer, u.ModelName, u.ModelNumber, u.ModelDescription}, u.Services...) {
			if !bounded(v) {
				t.Fatalf("an unbounded or unstripped field: %q", v)
			}
		}
		if len(u.Services) > maxServices || !slices.IsSorted(u.Services) || slices.Contains(u.Services, "") {
			t.Fatalf("services = %q; want at most %d, sorted, none empty", u.Services, maxServices)
		}
		_ = servicesFact(u.Services)
	})
}

// The tunnel has no framing but the ';': the stream is cut wherever the
// reads fall. Whatever arrives, an answer is kept only for a code that was
// asked, bounded and stripped; the carry between reads stays within its
// bound; and — for a stream with no run long enough to be dropped — the
// answers are the ones the frames hold, the first of each, however the reads
// split them.
func FuzzTunnelFrames(f *testing.F) {
	f.Add([]byte("TIT:Song\x1b[31m;PLA:1;STA:NET,0,83,0,0,3,0,0,1,0;"))
	f.Add([]byte("VER:29-1d316f0c-10;PEQ:0@Flat,1@Classical; VER:30;\r\nLST:NET,BT"))
	f.Add([]byte(";;:;VER;ver:1;TOOLONGCODE:1;VE R:1;MXV:;"))
	f.Add(append(bytes.Repeat([]byte("A"), maxTunnelCarry+2000), []byte(";VER:29;")...))
	f.Fuzz(func(t *testing.T, data []byte) {
		a, b := net.Pipe()
		defer a.Close()
		go func() {
			b.Write(data)
			b.Close()
		}()
		tc := &tunnelConn{conn: a, asked: map[string]bool{}, stop: func() bool { return true }}
		for _, code := range tunnelQueries {
			tc.asked[code] = true
		}
		got := map[string]string{}
		// a want no frame can answer: the read runs to the end of the stream
		if hit, err := tc.await("\x00", time.Now().Add(30*time.Second), got); hit || err == nil {
			t.Fatalf("await = %v, %v; want the stream's end as an error", hit, err)
		}
		if len(tc.buf) > maxTunnelCarry {
			t.Fatalf("carry of %d bytes, bound %d", len(tc.buf), maxTunnelCarry)
		}
		for code, val := range got {
			if !slices.Contains(tunnelQueries, code) || !bounded(val) {
				t.Fatalf("kept %q = %q", code, val)
			}
		}
		// The differential: only for streams in which no run without a ';'
		// can reach the carry bound, whatever the read sizes (1024 at most).
		frames := strings.Split(string(data), ";")
		want := map[string]string{}
		for _, frame := range frames[:len(frames)-1] { // the last is the unterminated tail
			if len(frame) > maxTunnelCarry-1024 {
				return
			}
			if code, val, ok := parseTunnelFrame(strings.TrimSpace(frame)); ok && tc.asked[code] {
				if _, dup := want[code]; !dup {
					want[code] = val
				}
			}
		}
		if len(frames[len(frames)-1]) <= maxTunnelCarry-1024 && !maps.Equal(got, want) {
			t.Fatalf("answers = %q\nwant      %q", got, want)
		}
	})
}
