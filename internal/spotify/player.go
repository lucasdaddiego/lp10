// The Web API calls: search, what is playing, what comes next, and the few
// player commands the tunnel has no code for.

package spotify

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

// Track is a song or a podcast episode, its text already safe for the
// terminal.
type Track struct {
	URI, Name, Artists, Album string
	Duration                  time.Duration
	Cover                     string // https address of the largest cover, "" when there is none
}

// Link is the item's page on open.spotify.com ("" for one that has none).
func (t Track) Link() string {
	p := strings.Split(t.URI, ":")
	if len(p) != 3 || p[0] != "spotify" || (p[1] != "track" && p[1] != "episode") {
		return ""
	}
	return "https://open.spotify.com/" + p[1] + "/" + url.PathEscape(p[2])
}

// Playback is what Spotify says is loaded, and where.
type Playback struct {
	DeviceID string
	Playing  bool
	Position time.Duration
	Track    Track
}

type apiImage struct {
	URL string `json:"url"`
}

// apiItem is a track or an episode as the API spells it.
type apiItem struct {
	URI        string `json:"uri"`
	Name       string `json:"name"`
	DurationMS int64  `json:"duration_ms"`
	IsPlayable *bool  `json:"is_playable"`
	Artists    []struct {
		Name string `json:"name"`
	} `json:"artists"`
	Album struct {
		Name   string     `json:"name"`
		Images []apiImage `json:"images"`
	} `json:"album"`
	Show struct {
		Name string `json:"name"`
	} `json:"show"`
	Images []apiImage `json:"images"`
}

func (it *apiItem) track() Track {
	names := make([]string, 0, len(it.Artists))
	for _, a := range it.Artists {
		names = append(names, a.Name)
	}
	if len(names) == 0 {
		names = append(names, it.Show.Name) // an episode
	}
	t := Track{
		URI: protocol.Bounded(it.URI, 100), Name: protocol.Bounded(it.Name, maxField),
		Artists: protocol.Bounded(strings.Join(names, ", "), maxField), Album: protocol.Bounded(it.Album.Name, maxField),
		Duration: time.Duration(max(it.DurationMS, 0)) * time.Millisecond,
	}
	for _, img := range append(it.Album.Images, it.Images...) { // widest first
		if strings.HasPrefix(img.URL, "https://") {
			t.Cover = img.URL
			break
		}
	}
	return t
}

// Search returns up to SearchLimit tracks for query.
func (c *Client) Search(ctx context.Context, query string) ([]Track, error) {
	var r struct {
		Tracks struct {
			Items []apiItem `json:"items"`
		} `json:"tracks"`
	}
	q := url.Values{"q": {query}, "type": {"track"}, "limit": {strconv.Itoa(SearchLimit)}}
	if err := c.call(ctx, http.MethodGet, "/v1/search", q, nil, &r); err != nil {
		return nil, err
	}
	var out []Track
	for _, it := range r.Tracks.Items {
		if trackURIRe.MatchString(it.URI) && (it.IsPlayable == nil || *it.IsPlayable) {
			out = append(out, it.track())
		}
	}
	return out, nil
}

// Player reads what is loaded on the account's active device; nil when
// nothing is.
func (c *Client) Player(ctx context.Context) (*Playback, error) {
	var r struct {
		Device struct {
			ID string `json:"id"`
		} `json:"device"`
		Playing    bool     `json:"is_playing"`
		ProgressMS int64    `json:"progress_ms"`
		Item       *apiItem `json:"item"`
	}
	q := url.Values{"additional_types": {"track,episode"}}
	if err := c.call(ctx, http.MethodGet, "/v1/me/player", q, nil, &r); err != nil {
		return nil, err
	}
	if r.Item == nil || r.Device.ID == "" {
		return nil, nil
	}
	return &Playback{DeviceID: r.Device.ID, Playing: r.Playing,
		Position: time.Duration(max(r.ProgressMS, 0)) * time.Millisecond, Track: r.Item.track()}, nil
}

// UpNext lists what Spotify will play after the current item.
func (c *Client) UpNext(ctx context.Context) ([]Track, error) {
	_, next, err := c.lineUp(ctx)
	return next, err
}

// lineUp is the URI of the current item ("" when there is none) and what
// comes after it, from one answer: the two always fit each other.
func (c *Client) lineUp(ctx context.Context) (current string, next []Track, err error) {
	var r struct {
		Current *apiItem  `json:"currently_playing"`
		Queue   []apiItem `json:"queue"`
	}
	if err := c.call(ctx, http.MethodGet, "/v1/me/player/queue", url.Values{}, nil, &r); err != nil {
		return "", nil, err
	}
	next = make([]Track, 0, len(r.Queue))
	for _, it := range r.Queue {
		next = append(next, it.track())
	}
	if r.Current != nil {
		current = r.Current.track().URI
	}
	return current, next, nil
}

// command sends a player command to one device and to no other: an empty ID
// is refused, since Spotify would take it to mean whichever device is active.
func (c *Client) command(ctx context.Context, method, path, deviceID string, q url.Values, in any) error {
	if deviceID == "" {
		return ErrNoDevice
	}
	q.Set("device_id", deviceID)
	err := c.call(ctx, method, path, q, in, nil)
	if err != nil {
		switch low := strings.ToLower(err.Error()); {
		case strings.Contains(low, "device not found"):
			return ErrNoDevice
		case strings.Contains(low, "no active device"):
			return ErrIdle
		}
	}
	return err
}

// Play starts one track on the device.
func (c *Client) Play(ctx context.Context, deviceID, uri string) error {
	return c.command(ctx, http.MethodPut, "/v1/me/player/play", deviceID, url.Values{}, map[string][]string{"uris": {uri}})
}

// Queue lines a track up after the current one.
func (c *Client) Queue(ctx context.Context, deviceID, uri string) error {
	return c.command(ctx, http.MethodPost, "/v1/me/player/queue", deviceID, url.Values{"uri": {uri}}, nil)
}

// ErrNotNext is a skip to a song that Spotify no longer has up next.
var ErrNotNext = errors.New("that song is no longer up next")

// errSkipShort is a skip that Spotify took and that did not get there.
var errSkipShort = errors.New("the skip ended before that song · pick it again")

// skipSettle is how long a skip gets to reach Spotify's own state between two
// looks at it; skipRounds how often the songs still missing are skipped again.
// Vars for the tests.
var (
	skipSettle = 700 * time.Millisecond
	skipRounds = 3
)

// SkipTo skips forward to the song uri, seen at row at of UpNext. Spotify has
// no command for that, so it is "next" as often as it takes: the playlist, the
// queue and the shuffle order stay what they are, which starting the song by
// itself would not leave them. The list is read again first, because one count
// too many or too few is the wrong song. And it is read again after: of eight
// skips in a row, all of them accepted, the box made seven (seen live
// 2026-12-23), so what is missing then is skipped too.
func (c *Client) SkipTo(ctx context.Context, deviceID, uri string, at int) error {
	if deviceID == "" {
		return ErrNoDevice
	}
	_, list, err := c.lineUp(ctx)
	if err != nil {
		return err
	}
	i := Nearest(list, uri, at)
	if i < 0 {
		return ErrNotNext
	}
	for range skipRounds {
		for range i + 1 {
			if err := c.command(ctx, http.MethodPost, "/v1/me/player/next", deviceID, url.Values{}, nil); err != nil {
				return err
			}
		}
		var there bool
		if there, i, err = c.landed(ctx, uri); there || err != nil {
			return err
		}
		if i < 0 {
			return ErrNotNext // past it, or in another list: more skips only go further
		}
	}
	return errSkipShort
}

// landed waits for the skips to settle and says whether uri plays, or else
// its row in what is up next (-1: not there). The skips reach Spotify's state
// one by one, up to 2 s apart (seen live 2026-12-23), so short of the song a
// place counts only when four looks in a row agree on it: skipping on from
// one still moving would go too far.
func (c *Client) landed(ctx context.Context, uri string) (there bool, row int, err error) {
	last, same := "", 0
	for {
		current, list, err := c.lineUp(ctx)
		switch {
		case err != nil:
			return false, -1, err
		case current == uri:
			return true, -1, nil
		case current != last:
			last, same = current, 0
		}
		if same++; same == 4 {
			return false, Nearest(list, uri, 0), nil
		}
		select {
		case <-time.After(skipSettle):
		case <-ctx.Done():
			return false, -1, ctx.Err()
		}
	}
}

// Nearest is the row of list that holds uri, the one closest to at when a
// song is in it more than once, or -1.
func Nearest(list []Track, uri string, at int) int {
	best := -1
	for i, t := range list {
		if t.URI == uri && (best < 0 || max(i-at, at-i) < max(best-at, at-best)) {
			best = i
		}
	}
	return best
}

// Seek moves the current item to pos.
func (c *Client) Seek(ctx context.Context, deviceID string, pos time.Duration) error {
	return c.command(ctx, http.MethodPut, "/v1/me/player/seek", deviceID,
		url.Values{"position_ms": {strconv.FormatInt(max(pos.Milliseconds(), 0), 10)}}, nil)
}
