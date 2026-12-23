// Package config handles the config file, paths, and persistent-state IO
// (snapshot cache, sweep baseline, atomic writes).
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/lucasdaddiego/lp10/internal/atomicfile"
)

// homeDir resolves the user's home directory, falling back to the passwd
// database (like Python's os.path.expanduser) when $HOME is unset, rather than
// silently producing a cwd-relative path.
func homeDir() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return ""
}

// Defaults. Field order is irrelevant; types drive the strict TOML coercion
// below.
const (
	// defHost is only a fallback: discovery (on by default) resolves the device's
	// real address at startup, so it works out of the box even as the DHCP lease
	// moves. With discover=false (or no mDNS responder) this literal must itself
	// resolve — a device not reachable as "lp10.local" then needs host set.
	defHost = "lp10.local"
	// DefaultName is the generic UI label. On a successful mDNS discovery the app
	// refines it to "LP10 · <device's advertised name>" (see main.go), so no room
	// name is hardcoded; a user-set `name` overrides it and also serves as the
	// discovery disambiguation hint among multiple LP10s.
	DefaultName = "LP10"
	defVolStep  = 2
)

// HostEnv pins the device host for a single run, overriding config and skipping
// mDNS discovery.
const HostEnv = "LP10_HOST"

// Config is the resolved runtime configuration. Warn carries a config-load
// problem to surface in the UI (empty string == no warning).
type Config struct {
	Host       string
	StateKey   string // the host as configured (file or LP10_HOST): keys the state files; discovery may rewrite Host
	Name       string
	VolStep    int
	Discover   bool   // attempt mDNS auto-discovery at startup (config input)
	Discovered bool   // set at runtime when discovery resolved the host
	Theme      string // auto|light|dark — auto follows the terminal's reported background
	Warn       string
	// Rediscover runs the startup search again and returns the address the
	// device answers at now. main sets it when discovery is allowed; nil
	// (discover=false, a pinned LP10_HOST) means the host never changes during
	// a run. The tunnel worker calls it after repeated failed dials: a box
	// that came back from a power cut with a new DHCP lease is not at Host
	// any more.
	Rediscover func(ctx context.Context) (host string, ok bool)
}

// themes is the set of accepted theme values.
var themes = map[string]bool{"auto": true, "light": true, "dark": true}

const defTheme = "auto"

// Load reads ~/.config/lp10/config.toml (honoring an absolute XDG_CONFIG_HOME), applies
// strict per-field typing, clamps vol_step, and lets LP10_HOST override the
// host for a single run.
func Load() Config {
	cfg := Config{Host: defHost, Name: DefaultName, VolStep: defVolStep, Discover: true, Theme: defTheme}

	// An absolute XDG_CONFIG_HOME, as the spec asks and as StateDir reads
	// XDG_STATE_HOME: a relative one is ignored.
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		base = ""
		if h := homeDir(); h != "" {
			base = filepath.Join(h, ".config")
		}
	}
	// Only read a config file when we have a real base dir: a "" home must not
	// resolve to a cwd-relative <cwd>/.config path that varies run to run.
	if base != "" {
		path := filepath.Join(base, "lp10", "config.toml")
		var data map[string]any
		_, err := toml.DecodeFile(path, &data)
		switch {
		case err == nil:
			if c := applyTOML(&cfg, data); len(c) > 0 {
				cfg.Warn = "config.toml: " + strings.Join(c, "; ")
			}
		case errors.Is(err, fs.ErrNotExist):
			// missing file is identical to no config — no warning
		default:
			// a broken file must not be silently identical to a missing one
			cfg.Warn = fmt.Sprintf("config.toml ignored: %v", err)
		}
	}

	// Clamp to a sane [1,100]: 0/negative would freeze the volume keys, and an
	// absurd step (e.g. a hostile config, or a float that saturated to MaxInt)
	// would overflow AdjustVol before clamp100 rescued it.
	cfg.VolStep = clampVol(cfg.VolStep)
	if h := os.Getenv(HostEnv); h != "" {
		cfg.Host = h
	}
	cfg.StateKey = cfg.Host
	return cfg
}

// configKeys are the recognised config.toml keys and the type each takes.
var configKeys = map[string]string{
	"host": "string", "name": "string", "discover": "bool", "theme": "string", "vol_step": "number",
}

// retiredKeys were config keys until firmware AR241CP_8747 removed ssh: the ssh
// user, the device's ping target, and the album art (the tunnel carries no
// cover). A config that still sets one is told why it no longer counts,
// rather than that the key is unknown.
var retiredKeys = map[string]bool{"user": true, "ping_host": true, "art": true, "art_mode": true}

// applyTOML copies recognized keys with strict typing: string fields accept
// only strings; vol_step accepts an integer or an integral float. Anything else
// (including a bool, or a string for a numeric field) is ignored, to avoid
// surprising coercions from typos — and reported, along with unknown keys, so
// a typo cannot silently keep the default (the returned complaints become the
// startup warning).
func applyTOML(cfg *Config, data map[string]any) (complaints []string) {
	keys := slices.Sorted(maps.Keys(data))
	for _, k := range keys {
		v := data[k]
		want, known := configKeys[k]
		if retiredKeys[k] {
			complaints = append(complaints, fmt.Sprintf("%s ignored (retired: ssh went with firmware AR241CP_8747, and the cover needs no setting)", k))
			continue
		}
		if !known {
			complaints = append(complaints, fmt.Sprintf("unknown key %q", k))
			continue
		}
		ok := false
		switch k {
		case "host", "name":
			var sv string
			if sv, ok = v.(string); ok && k == "host" && strings.TrimSpace(sv) == "" {
				// an empty host dials ":2018", which Go dials on THIS machine
				complaints = append(complaints, "host ignored (empty)")
				continue
			}
			if ok {
				if k == "host" {
					cfg.Host = sv
				} else {
					cfg.Name = sv
				}
			}
		case "discover":
			var bv bool
			if bv, ok = v.(bool); ok {
				cfg.Discover = bv
			}
		case "theme":
			sv, isStr := v.(string)
			if isStr && !themes[sv] {
				complaints = append(complaints, fmt.Sprintf("theme %q ignored (auto|light|dark)", sv))
				continue
			}
			if ok = isStr; ok {
				cfg.Theme = sv
			}
		case "vol_step":
			switch n := v.(type) {
			case int64:
				if int64(int(n)) == n {
					cfg.VolStep, ok = int(n), true
				}
			case float64:
				// allow an integral float like 2.0, but reject values outside int
				// range so the conversion can't overflow to a garbage/negative
				// step (float64(MaxInt) rounds UP to 2^63 on 64-bit systems, so
				// comparing against it inclusively still admitted exactly the
				// first invalid value).
				limit := float64(uint64(1) << (strconv.IntSize - 1))
				if n == math.Trunc(n) && n >= -limit && n < limit {
					cfg.VolStep, ok = int(n), true
				}
			}
		}
		if !ok {
			complaints = append(complaints, fmt.Sprintf("%s ignored (want %s)", k, want))
		}
	}
	return complaints
}

// StateDir is the persistent-state directory, or "" when it cannot be created —
// callers degrade to a session without persistence rather than crashing. It
// is LP10_STATE_DIR, else $XDG_STATE_HOME/lp10 (an absolute XDG_STATE_HOME,
// as the spec asks: a relative one is ignored), else ~/.local/state/lp10.
func StateDir() string {
	d := os.Getenv("LP10_STATE_DIR")
	if d == "" {
		if x := os.Getenv("XDG_STATE_HOME"); filepath.IsAbs(x) {
			d = filepath.Join(x, "lp10")
		} else if h := homeDir(); h != "" {
			d = filepath.Join(h, ".local", "state", "lp10")
		} else {
			return "" // no home: degrade to no-persistence, not a cwd-relative dir
		}
	}
	if err := os.MkdirAll(d, 0o700); err != nil {
		return ""
	}
	return d
}

var slugRe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// slug is the state files' old key: every rune outside [A-Za-z0-9._-] became
// "_", so "fe80::1" and "fe80__1" shared one file. statePath still reads it.
func slug(host string) string {
	return slugRe.ReplaceAllString(host, "_")
}

// fileKey is host as a file name, one name per host: every byte outside
// [A-Za-z0-9._-] is written %XX, the "%" itself included. A host already
// safe as a name ("lp10.local", "192.168.1.40") keeps its old file name.
func fileKey(host string) string {
	var b strings.Builder
	for i := 0; i < len(host); i++ {
		switch c := host[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '.', c == '_', c == '-':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// statePath is the state dir's kind-<fileKey>.json for cfg's StateKey, or ""
// when there is no usable state dir. When that file does not exist yet but
// the one under the old slug name does, it starts as a copy of that one, so
// no saved state is lost; the old file stays, as another host may still map
// to it.
func statePath(kind string, cfg Config) string {
	d := StateDir()
	if d == "" {
		return ""
	}
	key := cfg.stateKey()
	p := filepath.Join(d, kind+"-"+fileKey(key)+".json")
	if old := filepath.Join(d, kind+"-"+slug(key)+".json"); old != p {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			if b, err := os.ReadFile(old); err == nil {
				_ = atomicfile.Write(p, b)
			}
		}
	}
	return p
}

// SnapshotPath is a per-device file under the state dir, or "" when there is
// no usable state dir. It keys on StateKey — the host as configured — not on
// Host, which discovery rewrites to whatever address the box holds today:
// keyed on the address, a new DHCP lease lost the first-paint snapshot.
func SnapshotPath(cfg Config) string {
	return statePath("snapshot", cfg)
}

// stateKey is StateKey, or Host for a Config built without Load (tests).
func (cfg Config) stateKey() string {
	if cfg.StateKey != "" {
		return cfg.StateKey
	}
	return cfg.Host
}

// SweepPath is `lp10 sweep`'s per-device baseline file under the state dir
// (the last sweep's findings, diffed against the next), or "" when there is no
// usable state dir.
func SweepPath(cfg Config) string {
	return statePath("sweep", cfg)
}

// SpotifyPath is the Spotify login file (client ID and refresh token) under
// the state dir, or "" when there is none. It belongs to the user, not to one
// box, so it carries no host.
func SpotifyPath() string {
	d := StateDir()
	if d == "" {
		return ""
	}
	return filepath.Join(d, "spotify.json")
}

func clampVol(v int) int {
	if v < 1 {
		return 1
	}
	if v > 100 {
		return 100
	}
	return v
}

// CachedSnapshot is the typed, versionless on-disk first-paint state. Its JSON
// tags preserve the existing cache contract so snapshots written by earlier
// releases remain readable.
//
// A snapshot written before firmware AR241CP_8747 also holds the track, its
// position and the play state; they are ignored on read — the tunnel names a
// track only when it changes, so a cached title could be long stale.
type CachedSnapshot struct {
	Vol int            `json:"vol"`
	EQ  map[string]int `json:"eq"`
}

// LoadSnapshot reads the cached snapshot. A corrupt file, non-object root, or
// field with the wrong JSON type returns nil so it cannot become a crash loop.
func LoadSnapshot(path string) *CachedSnapshot {
	if path == "" {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var root map[string]json.RawMessage
	if json.Unmarshal(b, &root) != nil || root == nil {
		return nil
	}
	var snap CachedSnapshot
	if json.Unmarshal(b, &snap) != nil {
		return nil
	}
	return &snap
}

// SaveSnapshot persists the snapshot as JSON. Failures are swallowed.
func SaveSnapshot(path string, snap CachedSnapshot) {
	if path == "" {
		return
	}
	b, err := json.Marshal(snap)
	if err != nil {
		return
	}
	_ = atomicfile.Write(path, b)
}
