package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// CallbackPath is where Callback must be served, and what the provider must know as the
// redirect address, after the public URL.
const CallbackPath = "/oidc/callback"

// login is a sign-in that is under way. The browser keeps it, sealed, so that nobody can fill
// the server with sign-ins that are never finished.
type login struct {
	State, Nonce, Verifier, Next string
	End                          time.Time
}

const loginLife = 10 * time.Minute

// maxSealed keeps the cookie below the 4096 bytes that browsers accept, with its name.
const maxSealed = 3800

func newSeal() (cipher.AEAD, error) {
	key := make([]byte, 32)
	_, _ = rand.Read(key) // never fails
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (a *Auth) sealLogin(l login) (string, error) {
	plain, err := json.Marshal(l)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(a.seal.Seal(nil, nil, plain, nil)), nil
}

func (a *Auth) openLogin(cookie string) (login, bool) {
	var l login
	sealed, err := base64.RawURLEncoding.DecodeString(cookie)
	if err != nil {
		return l, false
	}
	plain, err := a.seal.Open(nil, nil, sealed, nil)
	if err != nil || json.Unmarshal(plain, &l) != nil {
		return l, false
	}
	return l, a.st.Now().Before(l.End)
}

// away means that the identity provider can't be asked now. It says why in our own words: the
// provider's could be of any length, and hold anything.
type away struct{ why string }

func (e away) Error() string { return "can't use the identity provider: " + e.why }

// rejected means that the provider, or what it says, does not vouch for the person.
type rejected string

func (e rejected) Error() string { return string(e) }

const maxReply = 1 << 20

// gate is the way to the provider for one piece of work. It limits the replies, and remembers
// what went wrong, as the libraries give that only as text with the reply in it.
type gate struct {
	mu     sync.Mutex
	failed string // "" while the provider works
	status int    // of the last reply
}

func (g *gate) context(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, &http.Client{Timeout: 10 * time.Second, Transport: g})
}

func (g *gate) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := http.DefaultTransport.RoundTrip(r)
	if err != nil {
		g.fail(reasonOf(err))
		return nil, err
	}
	if resp.StatusCode >= 500 {
		g.fail(fmt.Sprintf("status %d", resp.StatusCode))
	}
	g.mu.Lock()
	g.status = resp.StatusCode
	g.mu.Unlock()
	resp.Body = &reply{ReadCloser: resp.Body, g: g, left: maxReply}
	return resp, nil
}

func (g *gate) fail(why string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failed == "" {
		g.failed = why
	}
}

// or is why the provider failed, or else this error.
func (g *gate) or(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failed != "" {
		return away{g.failed}
	}
	return err
}

// refusedUs is the error for a provider that works but does not accept what this server sent.
func (g *gate) refusedUs(what string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return fmt.Errorf("%s (status %d)", what, g.status)
}

// noToken is the error for a code that brought no token. Only invalid_grant is about the code.
func (g *gate) noToken(err error) error {
	var no *oauth2.RetrieveError
	if errors.As(err, &no) && no.ErrorCode == "invalid_grant" {
		return rejected("the code was not accepted")
	}
	g.mu.Lock()
	status := g.status
	g.mu.Unlock()
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return g.refusedUs("the identity provider does not accept this server; check --oidc-client-id and OIDC_CLIENT_SECRET")
	case http.StatusOK:
		return away{"its answer to the code is not usable"}
	}
	return away{fmt.Sprintf("status %d for the code", status)}
}

// why is what went wrong, or the last status.
func (g *gate) why() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.failed != "" {
		return g.failed
	}
	return fmt.Sprintf("status %d", g.status)
}

type reply struct {
	io.ReadCloser
	g    *gate
	left int
}

func (r *reply) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	if r.left -= n; r.left < 0 {
		r.g.fail("its reply is too large")
		return 0, errors.New("the reply is too large")
	}
	if err != nil && !errors.Is(err, io.EOF) {
		r.g.fail(reasonOf(err))
	}
	return n, err
}

// reasonOf names the kind of a connection's error.
func reasonOf(err error) string {
	var timeout net.Error
	var name *net.DNSError
	var cert *tls.CertificateVerificationError
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return "it takes too long"
	case errors.As(err, &name):
		return "its name is not found"
	case errors.As(err, &cert):
		return "its certificate is not trusted"
	}
	return "the connection failed"
}

// fetch is one attempt to get the provider's settings, for everyone who waits for them.
type fetch struct {
	done chan struct{} // closed when the rest is set
	p    *oidc.Provider
	err  error
	end  time.Time
}

// rest is how long a failure counts before the provider is asked again.
const rest = 5 * time.Second

// connect gets the provider's settings, once it has them for good. Until then it asks again, so
// that this server can start before the provider does.
func (a *Auth) connect(ctx context.Context) (*oidc.Provider, *oauth2.Config, error) {
	a.mu.Lock()
	f := a.started
	again := f == nil
	if f != nil {
		select {
		case <-f.done:
			again = f.err != nil && a.st.Now().Sub(f.end) >= rest
		default:
		}
	}
	if again {
		f = &fetch{done: make(chan struct{})}
		a.started = f
		go a.fetch(f)
	}
	a.mu.Unlock()
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-f.done:
	}
	if f.err != nil {
		return nil, nil, f.err
	}
	scopes := []string{oidc.ScopeOpenID, "profile"}
	if a.cfg.Group != "" {
		scopes = append(scopes, "groups")
	}
	return f.p, &oauth2.Config{ClientID: a.cfg.ClientID, ClientSecret: a.cfg.ClientSecret, Endpoint: f.p.Endpoint(),
		RedirectURL: a.cfg.PublicURL + CallbackPath, Scopes: scopes}, nil
}

// fetch belongs to no request, as many may wait for it.
func (a *Auth) fetch(f *fetch) {
	defer close(f.done)
	g := &gate{}
	p, err := oidc.NewProvider(g.context(context.Background()), a.cfg.Issuer)
	if err != nil {
		why := "its settings are not usable; check --oidc-issuer"
		if g.status != http.StatusOK {
			why = fmt.Sprintf("status %d; check --oidc-issuer", g.status)
		}
		f.err = g.or(away{why})
		a.log.Err(f.err).Msg("Nobody can sign in")
	}
	f.p, f.end = p, a.st.Now()
}

// finish exchanges the code for a person who may come in. Its errors hold nothing from the
// provider, as they are logged.
func (a *Auth) finish(ctx context.Context, l login, code string) (person, error) {
	p, cfg, err := a.connect(ctx)
	if err != nil {
		return person{}, err
	}
	g := &gate{}
	ctx = g.context(ctx)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(l.Verifier))
	if err != nil {
		return person{}, g.or(g.noToken(err))
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return person{}, away{"its answer to the code has no ID token"}
	}
	// The keys are fetched each time, through the gate.
	id, err := p.VerifierContext(ctx, &oidc.Config{ClientID: a.cfg.ClientID, Now: a.st.Now}).Verify(ctx, raw)
	if err != nil {
		// The library gives this only as text. TestWhatFailsAtTheEnd notices if it changes.
		if strings.Contains(err.Error(), "failed to verify signature: fetching keys") {
			return person{}, away{fmt.Sprintf("the signing keys can't be read (%s)", g.why())}
		}
		return person{}, rejected("the ID token is not valid")
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(l.Nonce)) != 1 {
		return person{}, rejected("the nonce is wrong")
	}
	if id.Subject == "" {
		return person{}, rejected("the ID token has no subject")
	}
	claims := map[string]any{}
	if err := id.Claims(&claims); err != nil {
		return person{}, rejected("the claims can't be read")
	}
	const username = "preferred_username"
	_, named := claims[username]
	_, grouped := claims[a.cfg.GroupsClaim]
	if (!named || !grouped && a.cfg.Group != "") && p.UserInfoEndpoint() != "" {
		info, err := p.UserInfo(ctx, cfg.TokenSource(ctx, token))
		if err != nil {
			return person{}, g.or(g.refusedUs("the user's details can't be read"))
		}
		if info.Subject != id.Subject {
			return person{}, rejected("the user's details are someone else's")
		}
		more := map[string]any{}
		if err := info.Claims(&more); err != nil {
			return person{}, rejected("the user's details can't be read")
		}
		for _, k := range []string{username, a.cfg.GroupsClaim} {
			if _, ok := claims[k]; !ok {
				claims[k] = more[k]
			}
		}
	}
	if a.cfg.Group != "" {
		groups, _ := claims[a.cfg.GroupsClaim].([]any)
		if !slices.ContainsFunc(groups, func(g any) bool { return g == any(a.cfg.Group) }) {
			return person{}, refusal{"the person is not in the group", "You are not in the group that may use this library."}
		}
	}
	name, _ := claims[username].(string)
	return person{subject: id.Subject, username: name}, nil
}

// Login sends the browser to the identity provider, and afterwards to the path in "next".
func (a *Auth) Login(w http.ResponseWriter, r *http.Request) {
	next := safeNext(r.URL.Query().Get("next"))
	if a.cfg.LocalUser != "" {
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}
	_, cfg, err := a.connect(r.Context())
	if err != nil { // logged by fetch, once for all who wait
		fail(w, http.StatusServiceUnavailable, "The sign-in service can't be reached. Try again shortly.")
		return
	}
	l := login{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Next: next, End: a.st.Now().Add(loginLife)}
	sealed, err := a.sealLogin(l)
	if err == nil && len(sealed) > maxSealed {
		l.Next = "/"
		sealed, err = a.sealLogin(l)
	}
	if err != nil {
		a.log.Err(err).Msg("Can't begin a sign-in")
		fail(w, http.StatusInternalServerError, "Something went wrong here.")
		return
	}
	a.setCookie(w, loginCookie, sealed, loginLife)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, cfg.AuthCodeURL(l.State, oidc.Nonce(l.Nonce), oauth2.S256ChallengeOption(l.Verifier)), http.StatusSeeOther)
}

// Callback is where the identity provider sends the browser back to. Serve it at CallbackPath.
func (a *Auth) Callback(w http.ResponseWriter, r *http.Request) {
	if a.cfg.LocalUser != "" {
		http.NotFound(w, r)
		return
	}
	l, ok := a.openLogin(a.cookie(r, loginCookie))
	a.setCookie(w, loginCookie, "", 0)
	q := r.URL.Query()
	if !ok || subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(l.State)) != 1 {
		fail(w, http.StatusBadRequest, "That sign-in has expired. Go to the start page to try again.")
		return
	}
	if q.Get("error") != "" {
		fail(w, http.StatusForbidden, "The sign-in was refused or cancelled.")
		return
	}
	account, err := a.enter(w, r, l, q.Get("code"))
	if err != nil {
		a.failed(w, r, err)
		return
	}
	a.log.Info().Str("account", account).Msg("Signed in")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, l.Next, http.StatusSeeOther)
}

// failed answers a sign-in that did not work: 403 if the person may not come in, and otherwise that
// it is not their fault.
func (a *Auth) failed(w http.ResponseWriter, r *http.Request, err error) {
	var no refusal
	var bad rejected
	var gone away
	log, status, show := a.log.Warn(), http.StatusForbidden, "The sign-in failed. Go to the start page to try again."
	switch {
	case errors.As(err, &no):
		show = no.show
	case errors.As(err, &bad):
	case r.Context().Err() != nil: // nobody waits for the answer
		status = http.StatusServiceUnavailable
	case errors.As(err, &gone):
		log, status, show = a.log.Error(), http.StatusServiceUnavailable, "The sign-in service can't be reached. Try again shortly."
	default:
		log, status, show = a.log.Error(), http.StatusInternalServerError, "Something went wrong here. Go to the start page to try again."
	}
	log.Str("reason", err.Error()).Msg("Sign-in failed")
	fail(w, status, show)
}

// enter signs a person in, and gives the ID of their account.
func (a *Auth) enter(w http.ResponseWriter, r *http.Request, l login, code string) (string, error) {
	p, err := a.finish(r.Context(), l, code)
	if err != nil {
		return "", err
	}
	account, err := a.accountOf(r.Context(), p)
	if err != nil {
		return "", err
	}
	return account.ID, a.newSession(w, r, account.ID)
}

// safeNext allows only paths on this site.
func safeNext(next string) string {
	u, err := url.Parse(next)
	if err != nil || u.IsAbs() || u.Host != "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") ||
		strings.ContainsAny(next, "\\\r\n\t") || len(next) > 2000 {
		return "/"
	}
	return next
}
