// Package auth decides who a request is from: a browser that signed in at the identity
// provider, a program with a token, or the one user of a server for development.
package auth

import (
	"context"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// sessionLife is counted from the sign-in. Signing in is what checks the group again, so use
// does not make a session longer.
const sessionLife = 7 * 24 * time.Hour

const sessionCookie, loginCookie = "freecad-librarian", "freecad-librarian-login"

// Config sets up an Auth: either for an identity provider, or for LocalUser.
type Config struct {
	Issuer, ClientID, ClientSecret string
	Group                          string // who may sign in; "" for everyone the provider knows
	GroupsClaim                    string
	PublicURL                      string // as browsers see this server, without a path
	Links                          []Link

	// LocalUser is who every request is from, for trying this out without an identity provider.
	// Listen is the server's address, which then must be a loopback one.
	LocalUser, Listen string

	Library string // the folder with everyone's folders
}

// Auth knows who a request is from. It is safe for concurrent use.
type Auth struct {
	cfg    Config
	st     *store.Store
	log    zerolog.Logger
	issuer string // whose accounts may be used
	secure bool   // the public URL has https
	seal   cipher.AEAD
	local  string // the ID of LocalUser's account
	guard  *http.CrossOriginProtection

	first sync.Mutex // held while a person may get an account

	mu      sync.Mutex
	started *fetch // of the provider's settings; nil before the first
}

// Who is the person a request is from, and what it may do for them.
type Who struct {
	Account store.Account
	Write   bool // false for a token that may only read; Account.ReadOnly is another matter
	Token   bool // it came with a token, so not from a browser
	Local   bool // nobody signed in: the server runs for LocalUser
}

// New checks the settings, and gives accounts the folders that Links names.
func New(ctx context.Context, cfg Config, st *store.Store, log zerolog.Logger) (*Auth, error) {
	a := &Auth{cfg: cfg, st: st, log: log, issuer: cfg.Issuer, guard: http.NewCrossOriginProtection()}
	if cfg.LocalUser != "" {
		return a, a.startLocal(ctx)
	}
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.ClientSecret == "" || cfg.GroupsClaim == "" || cfg.PublicURL == "" {
		return nil, errors.New("sign-in needs --oidc-issuer, --oidc-client-id, OIDC_CLIENT_SECRET in the environment, --oidc-groups-claim and --public-url")
	}
	if _, err := webAddress(cfg.Issuer); err != nil {
		return nil, errors.New("--oidc-issuer must be an https address")
	}
	public, err := webAddress(cfg.PublicURL)
	if err != nil || strings.Trim(public.Path, "/") != "" || public.RawQuery != "" || public.Fragment != "" {
		return nil, errors.New("--public-url must be like https://designs.example.org, without a path")
	}
	a.cfg.PublicURL = public.Scheme + "://" + public.Host
	a.secure = public.Scheme == "https"
	if cfg.Group != "" && strings.TrimSpace(cfg.Group) == "" {
		return nil, errors.New("--oidc-group is blank")
	}
	if a.seal, err = newSeal(); err != nil {
		return nil, err
	}
	if err := a.link(ctx); err != nil {
		return nil, err
	}
	if cfg.Group == "" {
		log.Warn().Msg("Without --oidc-group everyone the identity provider knows may sign in")
	}
	return a, nil
}

// webAddress accepts https, and http on this machine only.
func webAddress(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, errors.New("not an https address")
	}
	return u, nil
}

// loopback tells whether a host, without a port, can only be this machine.
func loopback(host string) bool {
	ip, err := netip.ParseAddr(host)
	return strings.EqualFold(host, "localhost") || err == nil && ip.IsLoopback()
}

// Identify tells who a request is from, or that it is from nobody who may come in. It asks the
// store each time, so that disabling an account works at once. A request that changes something
// needs a check of its origin too, if it did not come with a token.
func (a *Auth) Identify(r *http.Request) (Who, bool) {
	local := a.cfg.LocalUser != ""
	if local && !a.fromHere(r) {
		return Who{}, false
	}
	who := Who{Local: local, Write: true}
	var err error
	if h, ok := r.Header["Authorization"]; ok {
		// Only the token counts then, so that a bad one is noticed.
		who.Token = true
		who.Account, who.Write, err = a.byToken(r.Context(), h)
	} else if local {
		who.Account, err = a.st.Account(r.Context(), a.local)
	} else if key := a.cookie(r, sessionCookie); key != "" {
		who.Account, err = a.st.SessionAccount(r.Context(), sha256.Sum256([]byte(key)))
	} else {
		return Who{}, false
	}
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) && r.Context().Err() == nil {
			a.log.Err(err).Msg("Can't look up who a request is from")
		}
		return Who{}, false
	}
	// Nobody checks any more whether a person from an earlier provider may still come in.
	if who.Account.Disabled || who.Account.Issuer != a.issuer || local && who.Account.ID != a.local {
		return Who{}, false
	}
	return who, true
}

// fromHere tells whether a request may be answered without a sign-in. Its browser was told an
// address of this machine, not a name that leads here; no proxy says that it passed it on; and it
// is from our own pages, or a person went to the page, maybe by a link elsewhere. A proxy that
// keeps silent and changes the Host header can't be noticed.
func (a *Auth) fromHere(r *http.Request) bool {
	for h := range r.Header {
		if h == "Forwarded" || h == "Via" || h == "X-Real-Ip" || strings.HasPrefix(h, "X-Forwarded-") || strings.HasPrefix(h, "Tailscale-User-") {
			return false
		}
	}
	// Another port of this machine is the same site, but not us.
	if from := r.Header.Get("Sec-Fetch-Site"); from == "cross-site" || from == "same-site" {
		visit := r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
		if !visit {
			return false
		}
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = strings.Trim(r.Host, "[]")
	}
	return loopback(host) && a.guard.Check(r) == nil
}

// newSession starts a session in this browser, and ends the one it had.
func (a *Auth) newSession(w http.ResponseWriter, r *http.Request, account string) error {
	key := rand.Text() + rand.Text()
	if err := a.st.AddSession(r.Context(), account, sha256.Sum256([]byte(key)), a.st.Now().Add(sessionLife)); err != nil {
		return err
	}
	if old := a.cookie(r, sessionCookie); old != "" {
		if err := a.st.EndSession(r.Context(), sha256.Sum256([]byte(old))); err != nil {
			return err
		}
	}
	a.setCookie(w, sessionCookie, key, sessionLife)
	return nil
}

// Logout ends the browser's session and goes to "/", which must not start a sign-in by itself.
// Route it for POST only.
func (a *Auth) Logout(w http.ResponseWriter, r *http.Request) {
	if key := a.cookie(r, sessionCookie); key != "" {
		if err := a.st.EndSession(r.Context(), sha256.Sum256([]byte(key))); err != nil {
			a.log.Err(err).Msg("Can't end a session")
			fail(w, http.StatusInternalServerError, "You are still signed in, as something went wrong here. Try again.")
			return
		}
	}
	a.setCookie(w, sessionCookie, "", 0)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// cookieName has the __Host- prefix where browsers allow it, which keeps other sites on the
// same domain from setting the cookie.
func (a *Auth) cookieName(name string) string {
	if a.secure {
		return "__Host-" + name
	}
	return name
}

func (a *Auth) setCookie(w http.ResponseWriter, name, value string, life time.Duration) {
	age := int(life.Seconds())
	if value == "" {
		age = -1
	}
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(name), Value: value, Path: "/", MaxAge: age,
		Secure: a.secure, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func (a *Auth) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(a.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

// fail tells a person at a browser what went wrong, as plain text.
func fail(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, message, status)
}
