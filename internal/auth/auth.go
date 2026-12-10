//go:build !proxyonly

// Package auth signs a person in (local mode only) and turns the stored
// credential into a signer for the HTTP layer. Signing in is for people,
// never agents: no credential is ever taken as an argument.
//
//   - Nextcloud: Login Flow v2. files opens the browser (or prints the
//     address) and polls until the app password arrives. The app password is
//     named after the User-Agent of the first request, "files CLI on <host>".
//     Logout revokes it on the server.
//   - kDrive: a personal API token read from stdin.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/wir-drei-digital/files/internal/errs"
	"github.com/wir-drei-digital/files/internal/store"
)

// Credential is what the store holds for one account.
type Credential struct {
	Backend string `json:"backend"`
	Server  string `json:"server,omitempty"`
	Login   string `json:"login,omitempty"`
	Secret  string `json:"secret"`
}

// Load reads the credential; nil when none is stored.
func Load(st store.Store) (*Credential, error) {
	b, err := st.Load()
	if err != nil || b == nil {
		return nil, err
	}
	var c Credential
	if err := json.Unmarshal(b, &c); err != nil || c.Secret == "" {
		return nil, store.ErrDecrypt
	}
	return &c, nil
}

// Save stores the credential.
func Save(st store.Store, c Credential) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return st.Save(b)
}

// Basic signs with login and app password (Nextcloud).
type Basic struct{ Login, Secret string }

// Sign sets the Authorization header.
func (b Basic) Sign(r *http.Request) error { r.SetBasicAuth(b.Login, b.Secret); return nil }

// Bearer signs with a token (kDrive).
type Bearer struct{ Token string }

// Sign sets the Authorization header.
func (b Bearer) Sign(r *http.Request) error {
	r.Header.Set("Authorization", "Bearer "+b.Token)
	return nil
}

// NewHTTPClient is the client for sign-in requests: no redirects, 10 s to
// connect, 30 s for a reply.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// CheckServer accepts only an https address (http with allowCustom, tests).
func CheckServer(server string, allowCustom bool) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSuffix(server, "/"))
	if err != nil || u.Host == "" || u.User != nil || (u.Scheme != "https" && !(allowCustom && u.Scheme == "http")) {
		return nil, errs.New(errs.Usage, "").Msg("the account's server must be an https address")
	}
	return u, nil
}

// SameServer reports whether two server addresses have the same origin.
func SameServer(a, b string) bool {
	ua, err1 := url.Parse(strings.TrimSuffix(a, "/"))
	ub, err2 := url.Parse(strings.TrimSuffix(b, "/"))
	return err1 == nil && err2 == nil && ua.Host != "" && sameOrigin(ua, ub)
}

func sameOrigin(a, b *url.URL) bool {
	return strings.EqualFold(a.Scheme, b.Scheme) && strings.EqualFold(a.Host, b.Host)
}

// Flow is a Nextcloud Login Flow v2.
type Flow struct {
	Server          string
	HTTP            *http.Client
	UserAgent       string
	AllowCustomBase bool
	// Show receives the address the person opens to approve the sign-in.
	Show func(loginURL string)
	// Poll is the wait between polls; Timeout ends the flow (Nextcloud
	// keeps a flow for 20 minutes).
	Poll    time.Duration
	Timeout time.Duration
}

type flowStart struct {
	Poll struct {
		Token    string `json:"token"`
		Endpoint string `json:"endpoint"`
	} `json:"poll"`
	Login string `json:"login"`
}

type flowResult struct {
	Server      string `json:"server"`
	LoginName   string `json:"loginName"`
	AppPassword string `json:"appPassword"`
}

func network(err error) error {
	if errors.Is(err, context.Canceled) {
		return err
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errs.New(errs.Transport, "timeout")
	}
	return errs.New(errs.Transport, "network")
}

func unexpected(code int) error {
	e := errs.New(errs.Server, "unexpected")
	e.Status = code
	return e
}

// Nextcloud runs the flow and returns the credential. It checks that the
// poll endpoint, the approval address and the returned server all belong
// to the configured server.
func (f *Flow) Nextcloud(ctx context.Context) (Credential, error) {
	base, err := CheckServer(f.Server, f.AllowCustomBase)
	if err != nil {
		return Credential{}, err
	}
	hc := f.HTTP
	if hc == nil {
		hc = NewHTTPClient()
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", base.String()+"/index.php/login/v2", nil)
	req.Header.Set("User-Agent", f.UserAgent)
	resp, err := hc.Do(req)
	if err != nil {
		return Credential{}, network(err)
	}
	var start flowStart
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&start)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || err != nil || start.Poll.Token == "" {
		return Credential{}, unexpected(resp.StatusCode)
	}
	poll, err1 := url.Parse(start.Poll.Endpoint)
	login, err2 := url.Parse(start.Login)
	if err1 != nil || err2 != nil || !sameOrigin(poll, base) || !sameOrigin(login, base) {
		return Credential{}, errs.New(errs.Refused, "other_account").Msg("the server named another address for the sign-in")
	}
	if f.Show != nil {
		f.Show(start.Login)
	}
	every, limit := f.Poll, f.Timeout
	if every == 0 {
		every = 2 * time.Second
	}
	if limit == 0 {
		limit = 20 * time.Minute
	}
	deadline := time.Now().Add(limit)
	for {
		select {
		case <-ctx.Done():
			return Credential{}, ctx.Err()
		case <-time.After(every):
		}
		if time.Now().After(deadline) {
			return Credential{}, errs.New(errs.Auth, "not_connected").Msg("the sign-in was not approved in time")
		}
		form := url.Values{"token": {start.Poll.Token}}
		req, _ := http.NewRequestWithContext(ctx, "POST", poll.String(), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", f.UserAgent)
		resp, err := hc.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return Credential{}, ctx.Err()
			}
			continue // a lost poll is harmless; the flow lives on
		}
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			// Not approved yet, or a passing hiccup: the flow lives on.
			resp.Body.Close()
			continue
		}
		var res flowResult
		err = json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&res)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || err != nil || res.AppPassword == "" {
			return Credential{}, unexpected(resp.StatusCode)
		}
		cred := Credential{Backend: "nextcloud", Server: base.String(), Login: res.LoginName, Secret: res.AppPassword}
		if got, err := url.Parse(strings.TrimSuffix(res.Server, "/")); err != nil || !sameOrigin(got, base) {
			_ = Revoke(ctx, hc, base.String(), cred)
			return Credential{}, errs.New(errs.Refused, "other_account").
				With("configured", base.Host).With("signed_in", hostOf(res.Server))
		}
		return cred, nil
	}
}

func hostOf(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Host
	}
	return "?"
}

// Revoke deletes the app password on the server. A 401 means it is gone
// already.
func Revoke(ctx context.Context, hc *http.Client, server string, c Credential) error {
	if hc == nil {
		hc = NewHTTPClient()
	}
	req, _ := http.NewRequestWithContext(ctx, "DELETE", strings.TrimSuffix(server, "/")+"/ocs/v2.php/core/apppassword", nil)
	req.Header.Set("OCS-APIRequest", "true")
	req.SetBasicAuth(c.Login, c.Secret)
	resp, err := hc.Do(req)
	if err != nil {
		return network(err)
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusUnauthorized:
		return nil
	}
	return unexpected(resp.StatusCode)
}

// SameLogin compares a configured login with the one that signed in.
func SameLogin(configured, got string) bool {
	return strings.EqualFold(strings.TrimSpace(configured), strings.TrimSpace(got))
}

// ReadToken reads a token from r (stdin): the first line, trimmed.
func ReadToken(r io.Reader) (string, error) {
	b, err := io.ReadAll(io.LimitReader(r, 1<<14))
	if err != nil {
		return "", err
	}
	tok, _, _ := strings.Cut(string(b), "\n")
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return "", errs.New(errs.Usage, "").Msg("no token on stdin")
	}
	return tok, nil
}
