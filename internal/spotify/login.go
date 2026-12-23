// The browser half of the login. The user opens URL, agrees, and Spotify sends
// the browser to a loopback address with a one-time code. When that browser
// runs on this machine the listener here takes it from there. When it runs
// elsewhere (lp10 on a machine with no browser, or over ssh) the page cannot
// load, but its address holds the same code: Submit takes it pasted.

package spotify

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lucasdaddiego/lp10/internal/protocol"
)

const (
	callbackPort = 8888
	callbackPath = "/callback"
	// RedirectURI is what the user registers in the Spotify dashboard. The
	// port may differ at login: for PKCE requests to a loopback address
	// Spotify matches the rest and lets the port vary.
	RedirectURI = "http://127.0.0.1:8888/callback"

	loginTimeout = 10 * time.Minute
)

// Login is one attempt, from StartLogin until Wait returns.
type Login struct {
	// URL is the Spotify page to open, in any browser on any machine.
	URL string

	c                                   *Client
	clientID, redirect, state, verifier string
	answer                              chan url.Values
	srv                                 *http.Server
}

// StartLogin prepares an attempt and listens for the browser's return.
func (c *Client) StartLogin() (*Login, error) {
	id := c.ClientID()
	if id == "" {
		return nil, errors.New("set the client ID first")
	}
	l := &Login{c: c, clientID: id, redirect: RedirectURI, state: rand.Text(),
		verifier: rand.Text() + rand.Text(), // 52 characters; PKCE asks for 43 to 128
		answer:   make(chan url.Values, 1)}
	// Loopback only: nothing else on the network can reach it.
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", callbackPort))
	if err != nil {
		// Any free port will do: for a PKCE request to a loopback IP literal
		// Spotify matches the registered URI's path and lets the port differ.
		ln, err = net.Listen("tcp4", "127.0.0.1:0")
	}
	if err == nil {
		l.redirect = fmt.Sprintf("http://%s%s", ln.Addr(), callbackPath)
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+callbackPath, l.callback)
		l.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
		go func() { _ = l.srv.Serve(ln) }()
	} // no listener at all still leaves the paste
	sum := sha256.Sum256([]byte(l.verifier))
	l.URL = c.accounts + "/authorize?" + url.Values{
		"client_id": {id}, "response_type": {"code"}, "redirect_uri": {l.redirect}, "scope": {scope},
		"state": {l.state}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
	}.Encode()
	return l, nil
}

// accept takes the query Spotify sent back, if it answers this attempt.
func (l *Login) accept(q url.Values) error {
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(l.state)) != 1 {
		return errors.New("that address is from another login attempt")
	}
	if q.Get("code") == "" && q.Get("error") == "" {
		return errors.New("that address carries no login code")
	}
	select {
	case l.answer <- q:
	default: // already answered
	}
	return nil
}

func (l *Login) callback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if err := l.accept(r.URL.Query()); err != nil {
		http.Error(w, "lp10: "+err.Error(), http.StatusBadRequest)
		return
	}
	fmt.Fprintln(w, "Back to lp10: you can close this page.")
}

// Submit takes the address the browser ended on, pasted by the user.
func (l *Login) Submit(address string) error {
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Path != callbackPath {
		return errors.New("paste the whole address, starting with http://127.0.0.1")
	}
	return l.accept(u.Query())
}

// Wait blocks until the browser (or Submit) answers, then completes the login
// and saves it. It ends the attempt either way.
func (l *Login) Wait(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	if l.srv != nil {
		defer func() {
			// let the browser's page finish before the listener goes
			sctx, stop := context.WithTimeout(context.Background(), time.Second)
			defer stop()
			_ = l.srv.Shutdown(sctx)
			_ = l.srv.Close()
		}()
	}
	var q url.Values
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New("the login timed out")
		}
		return ctx.Err()
	case q = <-l.answer:
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			return errors.New("the login was declined in the browser")
		}
		return fmt.Errorf("login failed at Spotify: %s", protocol.Bounded(e, 60))
	}
	r, err := l.c.token(ctx, url.Values{
		"grant_type": {"authorization_code"}, "code": {q.Get("code")}, "redirect_uri": {l.redirect},
		"client_id": {l.clientID}, "code_verifier": {l.verifier},
	})
	switch {
	case errors.Is(err, errGrant):
		return errors.New("the login code expired · start again")
	case err != nil:
		return err
	case r.RefreshToken == "":
		return errors.New("login failed · no refresh token from Spotify")
	}
	if err := l.c.store(saved{ClientID: l.clientID, RefreshToken: r.RefreshToken, Scope: cmp.Or(r.Scope, scope)}, r.AccessToken, expiry(r)); err != nil {
		return fmt.Errorf("logged in, but the login could not be saved: %w", err)
	}
	return nil
}
