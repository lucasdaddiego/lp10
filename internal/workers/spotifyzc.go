// The Spotify ZeroConf worker: the engine's own unauthenticated HTTP endpoint,
// found over mDNS (_spotify-connect._tcp) and read with one GET. Like the LSSDP
// probe it needs no tunnel, so it keeps answering "is Spotify actually up, on
// which eSDK, signed in as whom" while :2018 is down — and it is the only
// surface that reports the signed-in user and the eSDK build at all. The port
// comes from the SRV record every time the endpoint is (re)found: it is per
// engine (the Pro engine answers on 9095, the legacy HiFi one on 9096). When
// the mDNS lookup draws no answer, which on some networks is most of the time,
// the box itself is asked on those two ports.

package workers

import (
	"context"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/lucasdaddiego/lp10/internal/config"
	"github.com/lucasdaddiego/lp10/internal/discovery"
	"github.com/lucasdaddiego/lp10/internal/protocol"
)

const (
	zcFindTimeout    = 1500 * time.Millisecond
	zcResolveTimeout = 1500 * time.Millisecond
	zcProbeTimeout   = 2 * time.Second
	zcDirectTimeout  = time.Second // per known port, when mDNS found nothing
	zcDisconnected   = 10 * time.Second
	zcConnected      = 30 * time.Second
	zcFirstProbeLag  = time.Second // let the tunnel and LSSDP go first at startup
)

// zcTarget is the worker's target: where the box is now (deviceHost; the
// endpoint is found over mDNS), or LP10_ZC_ADDR — a fixed host:port that skips
// mDNS (tests point it at a local HTTP server); set-but-empty disables the
// worker entirely, as the hermetic e2e runs do.
func zcTarget(st *protocol.State, cfg config.Config) (host, fixed string, enabled bool) {
	if a, set := os.LookupEnv("LP10_ZC_ADDR"); set {
		return "", a, a != ""
	}
	h := deviceHost(st, cfg)
	return h, "", h != ""
}

// zcResolve turns the configured host into the IPv4 the mDNS A records are
// matched against (nil when it is unresolvable — matching then falls back to
// the SRV host name).
func zcResolve(ctx context.Context, host string) net.IP {
	rctx, cancel := context.WithTimeout(ctx, zcResolveTimeout)
	defer cancel()
	return discovery.ResolveIPv4(rctx, host)
}

// zcFind is the mDNS lookup, a var so tests can stand in a fake advertiser
// without putting multicast on the wire.
var zcFind = discovery.FindSpotifyZC

// zcPorts are the engines' known ports, tried on the box's own address when
// mDNS names none. A var so tests put nothing on the wire.
var zcPorts = []int{9095, 9096}

// zcDirect asks the box's address for getInfo on each known port.
func zcDirect(ctx context.Context, ip net.IP) (addr string, port int, info discovery.SpotifyZCInfo, ok bool) {
	if ip == nil {
		return "", 0, info, false
	}
	for _, p := range zcPorts {
		addr := net.JoinHostPort(ip.String(), strconv.Itoa(p))
		if info, ok := discovery.ProbeSpotifyZC(ctx, addr, zcDirectTimeout); ok {
			return addr, p, info, true
		}
	}
	return "", 0, info, false
}

func zcWorker(ctx context.Context, control *runControl, st *protocol.State, cfg config.Config) {
	host, fixed, ok := zcTarget(st, cfg)
	if !ok {
		return
	}
	addr, port := fixed, 0
	// placed: the endpoint was matched to the box, not taken for being the only
	// Spotify speaker around (discovery.pickSpotify). Songs go to its device ID,
	// so an unplaced one must not supply it.
	placed := fixed != ""
	if fixed != "" {
		if _, p, err := net.SplitHostPort(fixed); err == nil {
			port = atoiOrZero(p)
		}
	}
	record := func(info discovery.SpotifyZCInfo) {
		zc := &protocol.SpotifyZC{StatusString: info.StatusString, ActiveUser: info.ActiveUser,
			LibraryVersion: info.LibraryVersion}
		if placed {
			zc.DeviceID = info.DeviceID
		}
		st.SetSpotifyZC(zc, port)
	}
	probe := func() {
		if fixed == "" {
			// A search may have found the box at a new address: the endpoint
			// held is the old address's, and is to be found again.
			if h, _, _ := zcTarget(st, cfg); h != host {
				host, addr = h, ""
			}
		}
		if addr == "" {
			ip := zcResolve(ctx, host)
			ep, found := zcFind(ctx, host, ip, zcFindTimeout)
			if !found {
				a, p, info, ok := zcDirect(ctx, ip)
				if !ok {
					st.SetSpotifyZC(nil, 0)
					return
				}
				addr, port, placed = a, p, true
				record(info)
				return
			}
			// Matched, not "has an address": the sole advertiser the lookup
			// falls back to can carry an A record and still be a neighbour's
			// speaker, and the box matched by its name can carry none.
			addr, port, placed = ep.Addr(), ep.Port, ep.Matched
		}
		info, ok := discovery.ProbeSpotifyZC(ctx, addr, zcProbeTimeout)
		if !ok {
			st.SetSpotifyZC(nil, port)
			if fixed == "" {
				addr = "" // the engine may have moved (or restarted on a new port): re-find it next time
			}
			return
		}
		record(info)
	}
	probeLoop(ctx, control, st, "zeroconf worker", probeCadence{first: zcFirstProbeLag, connected: zcConnected, disconnected: zcDisconnected}, probe)
}

// atoiOrZero parses a port string leniently: a test override with a bad port
// simply reports port 0 rather than failing the worker.
func atoiOrZero(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
		if n > 65535 {
			return 0
		}
	}
	return n
}
