package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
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

func withClient(ctx context.Context) context.Context {
	return oidc.ClientContext(ctx, &http.Client{Timeout: 10 * time.Second})
}

// connect asks for the provider's settings until it has them, so that this server can start
// before the provider does.
func (a *Auth) connect() (*oidc.Provider, *oauth2.Config, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.provider == nil {
		// Not the request's context: the provider keeps it for its keys.
		p, err := oidc.NewProvider(withClient(context.Background()), a.cfg.Issuer)
		if err != nil {
			return nil, nil, err
		}
		a.provider = p
	}
	scopes := []string{oidc.ScopeOpenID, "profile"}
	if a.cfg.Group != "" {
		scopes = append(scopes, "groups")
	}
	return a.provider, &oauth2.Config{ClientID: a.cfg.ClientID, ClientSecret: a.cfg.ClientSecret, Endpoint: a.provider.Endpoint(),
		RedirectURL: a.cfg.PublicURL + CallbackPath, Scopes: scopes}, nil
}

// finish exchanges the code for a person who may come in. Its errors hold nothing from the
// provider, as they are logged.
func (a *Auth) finish(ctx context.Context, l login, code string) (person, error) {
	p, cfg, err := a.connect()
	if err != nil {
		return person{}, err
	}
	ctx = withClient(ctx)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(l.Verifier))
	if err != nil {
		return person{}, errors.New("the code was not accepted")
	}
	raw, ok := token.Extra("id_token").(string)
	if !ok {
		return person{}, errors.New("no ID token")
	}
	id, err := p.Verifier(&oidc.Config{ClientID: a.cfg.ClientID, Now: a.st.Now}).Verify(ctx, raw)
	if err != nil {
		return person{}, errors.New("the ID token is not valid")
	}
	if subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(l.Nonce)) != 1 {
		return person{}, errors.New("the nonce is wrong")
	}
	if id.Subject == "" {
		return person{}, errors.New("the ID token has no subject")
	}
	claims := map[string]any{}
	if err := id.Claims(&claims); err != nil {
		return person{}, errors.New("the claims can't be read")
	}
	const username = "preferred_username"
	_, named := claims[username]
	_, grouped := claims[a.cfg.GroupsClaim]
	if (!named || !grouped && a.cfg.Group != "") && p.UserInfoEndpoint() != "" {
		info, err := p.UserInfo(ctx, cfg.TokenSource(ctx, token))
		if err != nil || info.Subject != id.Subject {
			return person{}, errors.New("the user's details can't be read")
		}
		more := map[string]any{}
		if err := info.Claims(&more); err != nil {
			return person{}, errors.New("the user's details can't be read")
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
	_, cfg, err := a.connect()
	if err != nil {
		a.log.Err(err).Msg("Can't reach the identity provider")
		fail(w, http.StatusServiceUnavailable, "The sign-in service can't be reached. Try again shortly.")
		return
	}
	l := login{State: rand.Text(), Nonce: rand.Text(), Verifier: oauth2.GenerateVerifier(), Next: next, End: a.st.Now().Add(loginLife)}
	sealed, err := a.sealLogin(l)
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
		a.log.Warn().Str("reason", err.Error()).Msg("Sign-in refused")
		show := "The sign-in failed. Go to the start page to try again."
		var no refusal
		if errors.As(err, &no) {
			show = no.show
		}
		fail(w, http.StatusForbidden, show)
		return
	}
	a.log.Info().Str("account", account).Msg("Signed in")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, l.Next, http.StatusSeeOther)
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
