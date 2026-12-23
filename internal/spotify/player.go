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
	AlbumURI                  string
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
		URI    string     `json:"uri"`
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
		AlbumURI: protocol.Bounded(it.Album.URI, 100),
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

// SkipTo goes forward to the song uri, seen at row at of UpNext, and leaves
// the playlist, the queue and the order of the songs what they are. Spotify's
// own app names the song in its "next"; the public API has no such thing. So
// the song is started inside its album or playlist when that is sure to keep
// the order (startInContext), and is otherwise reached by "next" as often as
// it takes. The list is read again first, because one count too many or too
// few is the wrong song. And it is read again after: of eight skips in a row,
// all of them accepted, the box made seven (seen live 2026-12-23), so what is
// missing then is skipped too.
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
	if i > 0 { // one "next" passes no other song
		if started, err := c.startInContext(ctx, deviceID, list[i], i+1); started || err != nil {
			return err
		}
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

// startInContext starts t at its place in the album or playlist that plays,
// one command for any distance, and reports whether it did. It does so only
// when the songs then go on as listed: not with shuffle on, where Spotify
// makes a new order, and only for a song that is known to be in there (one
// from the queue, or that Spotify added, may not be). An album is named by
// the song. A playlist has to be read, which is worth it only while that is
// fewer requests than the skips it saves; one that may not be read is skipped
// through as well.
func (c *Client) startInContext(ctx context.Context, deviceID string, t Track, skips int) (started bool, err error) {
	var r struct {
		Shuffle bool `json:"shuffle_state"`
		Context struct {
			URI string `json:"uri"`
		} `json:"context"`
	}
	r.Shuffle = true // unless Spotify says that it is off
	if err := c.call(ctx, http.MethodGet, "/v1/me/player", url.Values{}, nil, &r); err != nil {
		return false, onlyWait(err)
	}
	if r.Shuffle || r.Context.URI == "" {
		return false, nil
	}
	if id, ok := strings.CutPrefix(r.Context.URI, "spotify:playlist:"); ok {
		if in, err := c.inPlaylist(ctx, id, t.URI, skips); !in {
			return false, onlyWait(err)
		}
	} else if r.Context.URI != t.AlbumURI {
		return false, nil
	}
	err = c.command(ctx, http.MethodPut, "/v1/me/player/play", deviceID, url.Values{},
		map[string]any{"context_uri": r.Context.URI, "offset": map[string]string{"uri": t.URI}})
	if err != nil {
		return false, onlyWait(err)
	}
	there, _, err := c.landed(ctx, t.URI)
	if !there && err == nil {
		err = errSkipShort
	}
	return true, err
}

// onlyWait keeps Spotify's 429 and drops any other error: the skips that
// come instead say what is wrong, if it is wrong for them too.
func onlyWait(err error) error {
	if wait, ok := errors.AsType[*WaitError](err); ok {
		return wait
	}
	return nil
}

// playlistPage is the most songs Spotify gives of a playlist at a time.
const playlistPage = 50

// inPlaylist reports whether uri is in the playlist, or false when that takes
// maxPages requests or more to know.
func (c *Client) inPlaylist(ctx context.Context, id, uri string, maxPages int) (bool, error) {
	for page := range maxPages {
		var r struct {
			Total int `json:"total"`
			Items []struct {
				Item struct {
					URI string `json:"uri"`
				} `json:"item"`
			} `json:"items"`
		}
		q := url.Values{"fields": {"total,items(item(uri))"}, "limit": {strconv.Itoa(playlistPage)}, "offset": {strconv.Itoa(page * playlistPage)}}
		if err := c.call(ctx, http.MethodGet, "/v1/playlists/"+url.PathEscape(id)+"/items", q, nil, &r); err != nil {
			return false, err
		}
		for _, it := range r.Items {
			if it.Item.URI == uri {
				return true, nil
			}
		}
		if pages := (r.Total + playlistPage - 1) / playlistPage; page+1 >= pages || pages >= maxPages {
			return false, nil
		}
	}
	return false, nil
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
