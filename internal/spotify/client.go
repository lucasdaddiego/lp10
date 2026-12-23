// Package spotify is lp10's optional Spotify Web API client: log in, search
// for tracks, start one on a given device. Nothing here runs until the user
// opens the search view and signs in; the player and the equalizer never need
// it.
//
// The login is OAuth's Authorization Code flow with PKCE under the user's own
// client ID, so there is no client secret. lp10 never sees the password: the
// browser hands back a one-time code (login.go), traded here for a refresh
// token, which is the one thing kept on disk (0600). It carries a single
// scope, starting playback; searching needs none.
package spotify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/lucasdaddiego/lp10/internal/atomicfile"
	"github.com/lucasdaddiego/lp10/internal/protocol"
)

const (
	defAccounts = "https://accounts.spotify.com"
	defAPI      = "https://api.spotify.com"

	scope = "user-modify-playback-state"

	// SearchLimit is the most results Spotify returns for one search request.
	SearchLimit = 10

	requestTimeout = 10 * time.Second
	maxBody        = 1 << 20
	maxField       = 200              // runes kept of a title, an artist list or an album
	expirySlack    = 30 * time.Second // refresh this long before the access token runs out
)

var (
	// ErrLogin means there is no usable login: never made, revoked, or past
	// the 180 days Spotify lets one live.
	ErrLogin = errors.New("log in to Spotify again")
	// ErrNoDevice means Spotify does not list the device for this account.
	ErrNoDevice = errors.New("this LP10 is not on your Spotify device list · pick it once in the Spotify app")
	// ErrPremium means the account may not start playback.
	ErrPremium = errors.New("starting playback needs Spotify Premium")
)

var (
	clientIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)
	trackURIRe = regexp.MustCompile(`^spotify:track:[A-Za-z0-9]{22}$`)
)

// ValidClientID reports whether s has the shape of a dashboard client ID.
func ValidClientID(s string) bool { return clientIDRe.MatchString(s) }

// Track is one search result, its text already safe for the terminal.
type Track struct {
	URI, Name, Artists, Album string
	Duration                  time.Duration
}

// saved is the file: the client ID and the refresh token. The access token
// lives an hour and stays in memory.
type saved struct {
	ClientID     string `json:"client_id"`
	RefreshToken string `json:"refresh_token,omitempty"`
}

// Client is safe for concurrent use. mu guards the fields and is never held
// across a request, so the UI can ask LoggedIn on every frame; refreshMu makes
// one refresh serve every request waiting for it.
type Client struct {
	path          string // "" keeps the login in memory only
	accounts, api string
	http          *http.Client

	refreshMu sync.Mutex
	mu        sync.Mutex
	saved     saved
	access    string
	expires   time.Time
}

// New returns a client over the login saved at path. A missing or unreadable
// file is simply no login.
func New(path string) *Client {
	c := &Client{path: path, accounts: defAccounts, api: defAPI, http: &http.Client{
		Timeout: requestTimeout,
		// The API answers directly; a redirect must not carry the token along.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
	c.saved = c.load()
	return c
}

// NewAt is New against other servers, for tests.
func NewAt(path, accounts, api string) *Client {
	c := New(path)
	c.accounts, c.api = accounts, api
	return c
}

func (c *Client) load() (s saved) {
	if c.path == "" {
		return s
	}
	b, err := os.ReadFile(c.path)
	if err != nil || json.Unmarshal(b, &s) != nil || !ValidClientID(s.ClientID) {
		return saved{}
	}
	return s
}

// store replaces the login and writes it. The error matters after a refresh
// that rotated the token: unsaved, the next run would have to log in again.
func (c *Client) store(s saved, access string, expires time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.saved, c.access, c.expires = s, access, expires
	if c.path == "" {
		return nil
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return atomicfile.Write(c.path, b)
}

// ClientID is the saved client ID ("" before setup).
func (c *Client) ClientID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saved.ClientID
}

// LoggedIn reports whether a login is held. Spotify may still refuse it.
func (c *Client) LoggedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saved.RefreshToken != ""
}

// SetClientID saves the client ID and drops any login made under another.
func (c *Client) SetClientID(id string) error {
	if !ValidClientID(id) {
		return errors.New("a client ID is 32 letters a-f and digits")
	}
	return c.store(saved{ClientID: id}, "", time.Time{})
}

// Forget drops the login and the client ID both.
func (c *Client) Forget() error { return c.store(saved{}, "", time.Time{}) }

// Logout forgets the login and keeps the client ID.
func (c *Client) Logout() error {
	return c.store(saved{ClientID: c.ClientID()}, "", time.Time{})
}

type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int    `json:"expires_in"`
	Error        string `json:"error"`
}

// errGrant is Spotify's invalid_grant: the code or refresh token is no good.
var errGrant = errors.New("invalid grant")

func (c *Client) token(ctx context.Context, form url.Values) (tokenReply, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.accounts+"/api/token", strings.NewReader(form.Encode()))
	if err != nil {
		return tokenReply{}, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	status, _, body, err := c.do(req)
	if err != nil {
		return tokenReply{}, err
	}
	var r tokenReply
	jerr := json.Unmarshal(body, &r)
	switch {
	case r.Error == "invalid_grant":
		return tokenReply{}, errGrant
	case status != http.StatusOK && r.Error != "":
		return tokenReply{}, fmt.Errorf("login failed at Spotify: %s", protocol.Bounded(r.Error, 60))
	case status != http.StatusOK:
		return tokenReply{}, fmt.Errorf("login failed at Spotify (HTTP %d)", status)
	case jerr != nil || r.AccessToken == "":
		return tokenReply{}, errors.New("login failed · unreadable answer from Spotify")
	}
	return r, nil
}

// do sends one request and reads its bounded body.
func (c *Client) do(req *http.Request) (int, http.Header, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		if ctxErr := req.Context().Err(); ctxErr != nil {
			return 0, nil, nil, ctxErr
		}
		return 0, nil, nil, errors.New("cannot reach Spotify · check the internet connection")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return 0, nil, nil, errors.New("the answer from Spotify was cut short")
	}
	return resp.StatusCode, resp.Header, body, nil
}

// accessToken returns a live access token, refreshing when it has run out or
// is the one Spotify just rejected (stale).
func (c *Client) accessToken(ctx context.Context, stale string) (string, error) {
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	c.mu.Lock()
	s, access, expires := c.saved, c.access, c.expires
	c.mu.Unlock()
	if s.RefreshToken == "" {
		return "", ErrLogin
	}
	if access != "" && access != stale && time.Now().Before(expires) {
		return access, nil
	}
	r, err := c.refresh(ctx, s)
	if errors.Is(err, errGrant) {
		// Another lp10 may have refreshed, and Spotify may then have retired
		// the token held here: the file has the newer one.
		if disk := c.load(); disk.ClientID == s.ClientID && disk.RefreshToken != "" && disk.RefreshToken != s.RefreshToken {
			s = disk
			r, err = c.refresh(ctx, s)
		}
	}
	if errors.Is(err, errGrant) {
		_ = c.Logout()
		return "", ErrLogin
	}
	if err != nil {
		return "", err // a network fault or a busy Spotify: the login stands
	}
	if r.RefreshToken != "" {
		s.RefreshToken = r.RefreshToken
	}
	// A failed save costs a login next run, not this request.
	_ = c.store(s, r.AccessToken, expiry(r))
	return r.AccessToken, nil
}

func (c *Client) refresh(ctx context.Context, s saved) (tokenReply, error) {
	return c.token(ctx, url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {s.RefreshToken}, "client_id": {s.ClientID},
	})
}

func expiry(r tokenReply) time.Time {
	return time.Now().Add(time.Duration(r.ExpiresIn)*time.Second - expirySlack)
}

// call makes one Web API request, refreshing the login once on a 401.
func (c *Client) call(ctx context.Context, method, path string, q url.Values, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		if payload, err = json.Marshal(in); err != nil {
			return err
		}
	}
	stale := ""
	for {
		tok, err := c.accessToken(ctx, stale)
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, method, c.api+path+"?"+q.Encode(), bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		status, header, body, err := c.do(req)
		switch {
		case err != nil:
			return err
		case status == http.StatusUnauthorized && stale == "":
			stale = tok
			continue
		case status < 200 || status > 299:
			return apiError(status, header, body)
		case out != nil && json.Unmarshal(body, out) != nil:
			return errors.New("unreadable answer from Spotify")
		}
		return nil
	}
}

// apiError words a failed Web API answer for the notice line.
func apiError(status int, header http.Header, body []byte) error {
	var r struct {
		Error struct {
			Message string `json:"message"`
			Reason  string `json:"reason"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &r)
	msg := protocol.Bounded(r.Error.Message, 80)
	switch {
	case status == http.StatusUnauthorized:
		return ErrLogin
	case r.Error.Reason == "PREMIUM_REQUIRED":
		return ErrPremium
	case status == http.StatusTooManyRequests:
		if s := protocol.Bounded(header.Get("Retry-After"), 8); s != "" {
			return fmt.Errorf("too many requests · Spotify asks to wait %s s", s)
		}
		return errors.New("too many requests · try again in a moment")
	case msg != "":
		return fmt.Errorf("refused by Spotify: %s", msg)
	}
	return fmt.Errorf("request failed at Spotify (HTTP %d)", status)
}

// Search returns up to SearchLimit tracks for query.
func (c *Client) Search(ctx context.Context, query string) ([]Track, error) {
	var r struct {
		Tracks struct {
			Items []struct {
				URI        string `json:"uri"`
				Name       string `json:"name"`
				DurationMS int64  `json:"duration_ms"`
				IsPlayable *bool  `json:"is_playable"`
				Artists    []struct {
					Name string `json:"name"`
				} `json:"artists"`
				Album struct {
					Name string `json:"name"`
				} `json:"album"`
			} `json:"items"`
		} `json:"tracks"`
	}
	q := url.Values{"q": {query}, "type": {"track"}, "limit": {fmt.Sprint(SearchLimit)}}
	if err := c.call(ctx, http.MethodGet, "/v1/search", q, nil, &r); err != nil {
		return nil, err
	}
	var out []Track
	for _, it := range r.Tracks.Items {
		if !trackURIRe.MatchString(it.URI) || it.IsPlayable != nil && !*it.IsPlayable {
			continue
		}
		names := make([]string, 0, len(it.Artists))
		for _, a := range it.Artists {
			names = append(names, a.Name)
		}
		out = append(out, Track{
			URI: it.URI, Name: protocol.Bounded(it.Name, maxField),
			Artists: protocol.Bounded(strings.Join(names, ", "), maxField),
			Album:   protocol.Bounded(it.Album.Name, maxField), Duration: time.Duration(max(it.DurationMS, 0)) * time.Millisecond,
		})
	}
	return out, nil
}

// Play starts one track on the device with this Spotify ID, and on no other:
// an empty ID is refused, since Spotify would take it to mean whichever
// device is active.
func (c *Client) Play(ctx context.Context, deviceID, uri string) error {
	if deviceID == "" {
		return ErrNoDevice
	}
	err := c.call(ctx, http.MethodPut, "/v1/me/player/play", url.Values{"device_id": {deviceID}},
		map[string][]string{"uris": {uri}}, nil)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "device not found") {
		return ErrNoDevice
	}
	return err
}
