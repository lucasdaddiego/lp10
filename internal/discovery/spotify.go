// Spotify Connect ZeroConf — the second ssh-free window into the box.
//
// The running Spotify engine advertises _spotify-connect._tcp over mDNS and
// serves a small unauthenticated HTTP endpoint at the advertised port
// (GET /zc?action=getInfo). Its answer carries what no other surface does
// without a root shell: whether the engine is up at all, which eSDK build it is
// running, and (when it says so) who is signed in. The port is per engine —
// the new engine answers on 9095, the legacy one on 9096 — which is exactly why
// it is taken from the SRV record rather than remembered.

package discovery

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

const spotifyService = "_spotify-connect._tcp.local"

// SpotifyEndpoint is one advertised ZeroConf HTTP endpoint.
type SpotifyEndpoint struct {
	Name string // the instance label, e.g. "Living"
	Host string // SRV target (.local host)
	Port int    // SRV port: per engine (the new one answers on 9095, the legacy one on 9096)
	// IP is the address to GET: the host's A record to dial (see dialable),
	// or — out of matchSpotify — the one that is the device's. nil when no A
	// record arrived.
	IP net.IP
	// Matched says the endpoint was placed at the caller's host, by address or
	// by name (matchSpotify). False for the sole advertiser FindSpotifyZC
	// falls back to: that one may be someone else's speaker, whether or not it
	// advertised an address, so what identifies the box (its device ID) must
	// not be taken from it.
	Matched bool
	// addrs are all the host's LAN A records: a box on Ethernet and Wi-Fi at
	// once advertises both addresses, and the device may be known by either.
	addrs []net.IP
}

// Addr is the host:port to GET: the IP when known, else the .local host.
func (e SpotifyEndpoint) Addr() string {
	h := strings.TrimSuffix(e.Host, ".")
	if len(e.IP) > 0 {
		h = e.IP.String()
	}
	return net.JoinHostPort(h, strconv.Itoa(e.Port))
}

// endpoints assembles the Spotify endpoints collected so far: PTRs for the
// service name the instances, SRVs give host+port, As give the host's
// addresses — LAN ones only, as for the LP10 itself (lanScoped): a spoofed
// advertiser must not point the getInfo GET at a third party. A host whose
// every address is off the LAN is no endpoint at all, not by its name either.
func (c *collector) endpoints() []SpotifyEndpoint {
	var out []SpotifyEndpoint
	for key, inst := range c.instances {
		// The target becomes the host of the getInfo GET when no A record
		// placed it (Addr). ProbeSpotifyZC assembles that URL, so URL syntax
		// in a spoofed target ('/', '?', '#', '@') fails the request rather
		// than choosing what is fetched — and a target that is merely not
		// ASCII (a room renamed "Baño") still works.
		s, ok := c.srv[key]
		if !ok || s.port == 0 {
			continue
		}
		e := SpotifyEndpoint{Name: instanceLabel(inst, c.service), Host: s.host, Port: int(s.port)}
		if ips := c.a[dnsKey(s.host)]; len(ips) > 0 {
			e.addrs = slices.DeleteFunc(slices.Clone(ips), func(ip net.IP) bool { return !lanScoped(ip) })
			// the address FindLP10 dials, so the endpoint matches the dialled device
			if e.IP = dialable(e.addrs); e.IP == nil {
				continue
			}
		}
		out = append(out, e)
	}
	slices.SortFunc(out, func(x, y SpotifyEndpoint) int {
		return cmp.Or(strings.Compare(x.Name, y.Name), strings.Compare(x.Host, y.Host))
	})
	return out
}

// matchSpotify finds the endpoint that is positively the device at host: by A
// record when the caller resolved host to ip — the address is the stronger
// identity, so it is tried across every endpoint before any name is, and a
// spoofed advertiser borrowing the device's host name cannot outrank the real
// one's address — else by SRV host name. Any of an endpoint's addresses
// matches, and the endpoint comes back with that one as its IP, so the GET
// goes to the address the caller already talks to. A host that is an IP
// literal names no SRV host: only a spoofer's target would spell it
// ("192.168.1.34" as four labels), so it is never matched by name.
func matchSpotify(eps []SpotifyEndpoint, host string, ip net.IP) (SpotifyEndpoint, bool) {
	if len(ip) > 0 {
		for _, e := range eps {
			if e.IP.Equal(ip) || slices.ContainsFunc(e.addrs, ip.Equal) {
				e.IP, e.Matched = ip, true
				return e, true
			}
		}
	}
	want := strings.ToLower(strings.TrimSuffix(host, "."))
	if net.ParseIP(want) != nil {
		return SpotifyEndpoint{}, false
	}
	for _, e := range eps {
		if hostMatches(e.Host, want) {
			e.Matched = true
			return e, true
		}
	}
	return SpotifyEndpoint{}, false
}

// hostMatches reports whether an SRV host names want (lower-cased, no trailing
// dot) in any of its spellings: bare, .local, or either side qualified.
func hostMatches(srvHost, want string) bool {
	h := strings.ToLower(strings.TrimSuffix(srvHost, "."))
	return want != "" && (h == want || h == want+".local" || strings.TrimSuffix(h, ".local") == want)
}

// pickSpotify is matchSpotify with one fallback: exactly one advertiser, no
// match, and nothing to place it by takes that one — a single Spotify speaker
// on the LAN that neither address nor name could be compared against is the
// box. An advertiser that could be compared and wasn't a match is someone
// else's speaker: with the LP10's own engine down (as the 8530 OTA left it),
// the neighbour's status must not stand in for it. Several advertisers with
// no match is a genuine ambiguity and yields nothing rather than a guess.
func pickSpotify(eps []SpotifyEndpoint, host string, ip net.IP) (SpotifyEndpoint, bool) {
	if e, ok := matchSpotify(eps, host, ip); ok {
		return e, true
	}
	if len(eps) == 1 && !placeable(eps[0], host, ip) {
		return eps[0], true
	}
	return SpotifyEndpoint{}, false
}

// placeable reports whether matchSpotify had a way to place e: an A record
// against a resolved device address, or an SRV host against a configured
// hostname (an IP-literal host says nothing about names).
func placeable(e SpotifyEndpoint, host string, ip net.IP) bool {
	if len(ip) > 0 && len(e.IP) > 0 {
		return true
	}
	want := strings.TrimSuffix(host, ".")
	return want != "" && net.ParseIP(want) == nil && e.Host != ""
}

// FindSpotifyZC queries mDNS for the Spotify Connect service on every interface
// (like FindLP10) and returns the endpoint belonging to host — matched by the
// address host resolves to, or by name — waiting up to timeout for a match and
// falling back to a sole advertiser; the endpoint's Matched tells the two
// apart. ip may be nil when the caller could not resolve the host. ctx (the
// runtime's) ends the window early on shutdown.
func FindSpotifyZC(ctx context.Context, host string, ip net.IP, timeout time.Duration) (SpotifyEndpoint, bool) {
	col := newServiceCollector(spotifyService)
	var early SpotifyEndpoint
	out := query(ctx, mdnsAddr, buildQuery(spotifyService), timeout, true, func(r reply) bool {
		rs, ok := parsePacket(r.data)
		if !ok {
			return false
		}
		col.add(rs)
		// Early exit only on a positive match; a sole advertiser is accepted
		// at the timeout, once nothing else has had its say.
		if e, ok := matchSpotify(col.endpoints(), host, ip); ok {
			early = e
			return true
		}
		return false
	})
	switch out {
	case queryStopped:
		return early, true
	case queryTimedOut:
		return pickSpotify(col.endpoints(), host, ip)
	}
	return SpotifyEndpoint{}, false
}

// SpotifyZCInfo is the getInfo answer, trimmed to what lp10 shows. Every string
// is LAN input: control-stripped and length-capped here, once.
type SpotifyZCInfo struct {
	Status         int    // 101 = OK on the device
	StatusString   string // "OK", "ERROR-…"
	ActiveUser     string // the signed-in Spotify user id ("" when nobody is)
	LibraryVersion string // the eSDK build, e.g. "3.203.239-g1d6bd565"
	Version        string // the ZeroConf API version, e.g. "2.9.0"
	RemoteName     string // the speaker's advertised name
	DeviceID       string // the Spotify Connect device ID, the one the Web API knows it by
}

const (
	maxZCField = 64
	maxZCBody  = 64 << 10
)

// zcField control-strips and caps one string field (maxZCField runes).
func zcField(v any) string {
	s, _ := v.(string)
	return protocol.Bounded(s, maxZCField)
}

// parseSpotifyZC decodes a getInfo body. false for anything that is not a JSON
// object carrying at least a status or a version.
func parseSpotifyZC(body []byte) (SpotifyZCInfo, bool) {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil || m == nil {
		return SpotifyZCInfo{}, false
	}
	info := SpotifyZCInfo{
		StatusString:   zcField(m["statusString"]),
		ActiveUser:     zcField(m["activeUser"]),
		LibraryVersion: zcField(m["libraryVersion"]),
		Version:        zcField(m["version"]),
		RemoteName:     zcField(m["remoteName"]),
		DeviceID:       zcField(m["deviceID"]),
	}
	if f, ok := m["status"].(float64); ok && f >= 0 && f < 1e6 {
		info.Status = int(f)
	}
	if info.Status == 0 && info.StatusString == "" && info.Version == "" {
		return SpotifyZCInfo{}, false
	}
	return info, true
}

// zcClient is the ZeroConf HTTP client: a LAN GET that ignores any HTTP_PROXY
// in the environment (a corporate proxy would answer for the speaker with a
// 502, and the row would read "no answer" while the engine is up) and follows
// no redirect (the engine answers 200 or nothing; a spoofed advertiser must
// not be able to send this process to GET an arbitrary URL).
var zcClient = &http.Client{
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// ProbeSpotifyZC GETs the endpoint's getInfo (addr is host:port) and parses the
// answer. One request, bounded by timeout and by ctx; false on any transport,
// status or shape failure.
func ProbeSpotifyZC(ctx context.Context, addr string, timeout time.Duration) (SpotifyZCInfo, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	// The URL is assembled, not concatenated: addr only ever lands in its
	// host, so nothing in addr can choose the path or the query (URL syntax
	// in it, such as a '/', '?', '#' or '@', fails the request instead).
	u := url.URL{Scheme: "http", Host: addr, Path: "/zc", RawQuery: "action=getInfo"}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return SpotifyZCInfo{}, false
	}
	resp, err := zcClient.Do(req)
	if err != nil {
		return SpotifyZCInfo{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return SpotifyZCInfo{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxZCBody))
	if err != nil {
		return SpotifyZCInfo{}, false
	}
	return parseSpotifyZC(body)
}
