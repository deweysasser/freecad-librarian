package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

const day = 24 * time.Hour

// provider is an identity provider that signs everyone in as next.
type provider struct {
	*httptest.Server
	now    func() time.Time
	signer *rsa.PrivateKey
	next   map[string]any
	info   map[string]any // userinfo
	change func(claims map[string]any)
	asked  url.Values
}

func newKey(t *testing.T) *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	return key
}

func newProvider(t *testing.T) *provider {
	key := newKey(t)
	p := &provider{signer: key}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/auth", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "userinfo_endpoint": p.URL + "/userinfo", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: key.Public(), KeyID: "k", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/userinfo", func(w http.ResponseWriter, _ *http.Request) { reply(w, p.info) })
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		p.asked = r.URL.Query()
		http.Redirect(w, r, p.asked.Get("redirect_uri")+"?code=c0de&state="+url.QueryEscape(p.asked.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if r.FormValue("code") != "c0de" || p.asked.Get("code_challenge_method") != "S256" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != p.asked.Get("code_challenge") {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		claims := map[string]any{"iss": p.URL, "aud": "client", "exp": p.now().Add(time.Hour).Unix(), "nonce": p.asked.Get("nonce")}
		for k, v := range p.next {
			claims[k] = v
		}
		if p.change != nil {
			p.change(claims)
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.signer}, (&jose.SignerOptions{}).WithHeader("kid", "k"))
		if err != nil {
			t.Error(err)
			return
		}
		token, err := jwt.Signed(signer).Claims(claims).Serialize()
		if err != nil {
			t.Error(err)
		}
		reply(w, map[string]any{"access_token": "acce55", "token_type": "Bearer", "id_token": token})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// site is a server with a page that says who asks, and a clock.
type site struct {
	*httptest.Server
	*Auth
	t       *testing.T
	p       *provider
	st      *store.Store
	library string
	cfg     Config
	now     time.Time
	log     *bytes.Buffer
}

func newSite(t *testing.T, change ...func(*Config)) *site {
	s := &site{t: t, p: newProvider(t), library: t.TempDir(), now: time.Now(), log: &bytes.Buffer{}}
	s.p.now = func() time.Time { return s.now }
	var err error
	s.st, err = store.Open(filepath.Join(t.TempDir(), "x.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.st.Close() })
	s.st.Now = s.p.now
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login", func(w http.ResponseWriter, r *http.Request) { s.Login(w, r) })
	mux.HandleFunc("GET "+CallbackPath, func(w http.ResponseWriter, r *http.Request) { s.Callback(w, r) })
	mux.HandleFunc("POST /logout", func(w http.ResponseWriter, r *http.Request) { s.Logout(w, r) })
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		who, ok := s.Identify(r)
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprintf(w, "%s write=%t token=%t local=%t at %s", who.Account.Dir, who.Write, who.Token, who.Local, r.URL.Path)
	})
	s.Server = httptest.NewTLSServer(mux)
	t.Cleanup(s.Close)
	s.cfg = Config{Issuer: s.p.URL, ClientID: "client", ClientSecret: "s3cret", Group: "makers", GroupsClaim: "groups",
		PublicURL: s.URL, Library: s.library}
	for _, c := range change {
		c(&s.cfg)
	}
	require.NoError(t, s.restart())
	return s
}

func (s *site) restart() (err error) {
	s.Auth, err = New(s.t.Context(), s.cfg, s.st, zerolog.New(s.log))
	return err
}

func (s *site) browser() *http.Client {
	jar, err := cookiejar.New(nil)
	require.NoError(s.t, err)
	c := *s.Client()
	c.Jar = jar
	return &c
}

func (s *site) do(c *http.Client, method, path string, header ...string) (int, string) {
	s.t.Helper()
	r, err := http.NewRequest(method, s.URL+path, nil)
	require.NoError(s.t, err)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	resp, err := c.Do(r)
	require.NoError(s.t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(s.t, err)
	return resp.StatusCode, string(b)
}

func (s *site) get(c *http.Client, path string) (int, string) { return s.do(c, "GET", path) }

// signIn signs a member of the group in, and gives the page the browser ends at.
func (s *site) signIn(sub, username string) (*http.Client, int, string) {
	s.p.next = map[string]any{"sub": sub, "preferred_username": username, "groups": []string{"others", "makers"}}
	c := s.browser()
	status, body := s.get(c, "/login?next=/x")
	return c, status, body
}

func (s *site) account(sub string) store.Account {
	s.t.Helper()
	a, err := s.st.AccountBySubject(s.t.Context(), s.p.URL, sub)
	require.NoError(s.t, err)
	return a
}

func (s *site) token(sub string, write bool, expires time.Time) string {
	s.t.Helper()
	secret, err := s.NewToken(s.t.Context(), s.account(sub).ID, "plugin", write, expires)
	require.NoError(s.t, err)
	return secret
}

// bearer is the status and page for a token.
func (s *site) bearer(secret string) (int, string) {
	return s.do(s.Client(), "GET", "/x", "Authorization", "Bearer "+secret)
}

func (s *site) accounts() int {
	all, err := s.st.Accounts(s.t.Context())
	require.NoError(s.t, err)
	return len(all)
}

func TestSignIn(t *testing.T) {
	s := newSite(t)
	c, status, body := s.signIn("sub-ann", "Ann")
	assert.Equal(t, 200, status)
	assert.Equal(t, "ann write=true token=false local=false at /x", body)
	assert.Equal(t, "S256", s.p.asked.Get("code_challenge_method"))
	assert.Equal(t, "openid profile groups", s.p.asked.Get("scope"))
	info, err := os.Stat(filepath.Join(s.library, "ann"))
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	assert.Zero(t, info.Mode()&0o007, "others on the machine")

	u, _ := url.Parse(s.URL)
	require.Len(t, c.Jar.Cookies(u), 1, "the sign-in's own cookie is gone")
	assert.Equal(t, "__Host-freecad-librarian", c.Jar.Cookies(u)[0].Name)

	key := c.Jar.Cookies(u)[0].Value
	status, _ = s.do(c, "POST", "/logout")
	assert.Equal(t, 401, status)
	status, _ = s.do(s.Client(), "GET", "/x", "Cookie", "__Host-freecad-librarian="+key)
	assert.Equal(t, 401, status, "the session itself ended, not only the cookie")

	for _, secret := range []string{"sub-ann", "Ann", "ann", "c0de", "acce55", "s3cret", key} {
		assert.NotContains(t, s.log.String(), secret)
	}
}

func TestCookieAttributes(t *testing.T) {
	s := newSite(t)
	w := httptest.NewRecorder()
	s.Login(w, httptest.NewRequest("GET", "/login", nil))
	got := w.Result().Cookies()
	require.Len(t, got, 1)
	assert.True(t, got[0].Secure && got[0].HttpOnly && got[0].SameSite == http.SameSiteLaxMode && got[0].Path == "/" && got[0].Domain == "")
	assert.True(t, strings.HasPrefix(got[0].Name, "__Host-"))

	s = newSite(t, func(c *Config) { c.PublicURL = "http://127.0.0.1:8080" })
	w = httptest.NewRecorder()
	s.Login(w, httptest.NewRequest("GET", "/login", nil))
	got = w.Result().Cookies()
	assert.False(t, got[0].Secure)
	assert.Equal(t, "freecad-librarian-login", got[0].Name)
}

func TestSigningInAgainEndsTheOldSession(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("sub-ann", "ann")
	u, _ := url.Parse(s.URL)
	key := c.Jar.Cookies(u)[0].Value
	status, _ := s.get(c, "/login")
	assert.Equal(t, 200, status)
	status, _ = s.do(s.Client(), "GET", "/x", "Cookie", "__Host-freecad-librarian="+key)
	assert.Equal(t, 401, status)
}

func TestBadSignIns(t *testing.T) {
	s := newSite(t)
	for name, change := range map[string]func(map[string]any){
		"nonce":      func(c map[string]any) { c["nonce"] = "x" },
		"no nonce":   func(c map[string]any) { delete(c, "nonce") },
		"audience":   func(c map[string]any) { c["aud"] = "other" },
		"issuer":     func(c map[string]any) { c["iss"] = "https://other.example" },
		"expired":    func(c map[string]any) { c["exp"] = s.now.Add(-time.Hour).Unix() },
		"no subject": func(c map[string]any) { delete(c, "sub") },
	} {
		s.p.change = change
		c, status, _ := s.signIn("sub-ann", "ann")
		assert.Equal(t, 403, status, name)
		status, _ = s.get(c, "/x")
		assert.Equal(t, 401, status, name)
	}
	s.p.change = nil

	good := s.p.signer
	s.p.signer = newKey(t)
	_, status, _ := s.signIn("sub-ann", "ann")
	assert.Equal(t, 403, status, "signature")
	s.p.signer = good

	// A sign-in that this browser did not begin.
	status, _ = s.get(s.browser(), CallbackPath+"?code=c0de&state=x")
	assert.Equal(t, 400, status)
	c := s.browser()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s.get(c, "/login")
	status, _ = s.get(c, CallbackPath+"?code=c0de&state=x")
	assert.Equal(t, 400, status, "state")
	s.get(c, "/login")
	status, _ = s.get(c, CallbackPath+"?code=c0de")
	assert.Equal(t, 400, status, "no state")

	assert.Zero(t, s.accounts())
	left, err := os.ReadDir(s.library)
	require.NoError(t, err)
	assert.Empty(t, left)
}

func TestOldSignInIsRefused(t *testing.T) {
	s := newSite(t)
	c := s.browser()
	var back string
	c.CheckRedirect = func(r *http.Request, _ []*http.Request) error {
		if r.URL.Path == CallbackPath {
			back = r.URL.RequestURI()
			return http.ErrUseLastResponse
		}
		return nil
	}
	s.p.next = map[string]any{"sub": "sub-ann", "preferred_username": "ann", "groups": []string{"makers"}}
	s.get(c, "/login")
	s.now = s.now.Add(11 * time.Minute)
	status, _ := s.get(c, back)
	assert.Equal(t, 400, status)
}

func TestGroup(t *testing.T) {
	s := newSite(t)
	for name, groups := range map[string]any{
		"another": []string{"makers2", "Makers"}, "none": []string{}, "text": "makers", "null": nil, "nested": []any{[]string{"makers"}},
	} {
		s.p.next = map[string]any{"sub": "eve", "preferred_username": "eve", "groups": groups}
		status, _ := s.get(s.browser(), "/login")
		assert.Equal(t, 403, status, name)
	}
	assert.Zero(t, s.accounts())

	// Groups that are only in the user's details, which must be the same user's.
	s.p.next = map[string]any{"sub": "ann", "preferred_username": "ann"}
	s.p.info = map[string]any{"sub": "other", "groups": []string{"makers"}}
	status, _ := s.get(s.browser(), "/login")
	assert.Equal(t, 403, status)
	s.p.info["sub"] = "ann"
	status, _ = s.get(s.browser(), "/login?next=/x")
	assert.Equal(t, 200, status)

	// Without a group to be in, everyone the provider knows may.
	s = newSite(t, func(c *Config) { c.Group = "" })
	s.p.next = map[string]any{"sub": "eve", "preferred_username": "eve"}
	status, _ = s.get(s.browser(), "/login")
	assert.Equal(t, 200, status)
	assert.Equal(t, "openid profile", s.p.asked.Get("scope"))
}

// Who leaves the group keeps the session until it ends, at most 7 days, and tokens until 90
// days after the last sign-in that worked. A refused one does not count.
func TestLeavingTheGroup(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("ann", "ann")
	secret := s.token("ann", true, time.Time{})
	s.now = s.now.Add(6 * day)
	s.p.next["groups"] = []string{"others"}
	status, _ := s.get(s.browser(), "/login")
	assert.Equal(t, 403, status)
	status, _ = s.get(c, "/x")
	assert.Equal(t, 200, status)

	s.now = s.now.Add(day)
	status, _ = s.get(c, "/x")
	assert.Equal(t, 401, status)
	status, _ = s.get(c, "/login")
	assert.Equal(t, 403, status)
	status, _ = s.bearer(secret)
	assert.Equal(t, 200, status)
	s.now = s.now.Add(83 * day)
	status, _ = s.bearer(secret)
	assert.Equal(t, 401, status)
}

func TestNext(t *testing.T) {
	for in, want := range map[string]string{
		"/d/x?q=a%22b#v2": "/d/x?q=a%22b#v2", "": "/", "//evil.example": "/", "https://evil.example": "/", `/\evil.example`: "/",
		"evil": "/", "/a\nb": "/", "/\t/evil.example": "/", "javascript:alert(1)": "/", "///evil.example": "/", "/" + strings.Repeat("a", 2000): "/",
	} {
		assert.Equal(t, want, safeNext(in), "%q", in)
	}
	s := newSite(t)
	s.p.next = map[string]any{"sub": "ann", "preferred_username": "ann", "groups": []string{"makers"}}
	_, body := s.get(s.browser(), "/login?next=//evil.example/x")
	assert.Contains(t, body, "at /")
	assert.NotContains(t, body, "evil")
}

func TestNewNameKeepsAccount(t *testing.T) {
	s := newSite(t)
	s.signIn("ann", "ann")
	before := s.account("ann")
	s.now = s.now.Add(time.Hour)
	_, _, body := s.signIn("ann", "bob\x1b[31m")
	assert.Contains(t, body, "ann write")
	after := s.account("ann")
	assert.Equal(t, before.ID, after.ID)
	assert.Equal(t, "ann", after.Dir)
	assert.Equal(t, "bob[31m", after.Name, "without control characters")
	assert.True(t, after.LastSignIn.Equal(s.now))
	assert.Equal(t, 1, s.accounts())
	assert.NoDirExists(t, filepath.Join(s.library, "bob"))
}

func TestSafeDir(t *testing.T) {
	for in, want := range map[string]string{
		"../x": "x", ".hidden": "hidden", "": "user", "a/b": "a-b", "..": "user", "/": "user", "Ann": "ann", "J\u00fcrgen": "jurgen",
		"Ju\u0308rgen": "jurgen", "ann@example.org": "ann-example.org", "\u0436": "user", "a\x00b": "a-b", `a\b`: "a-b", "~syncthing~a": "syncthing-a",
		"\uff41nn": "ann", "\xff": "user", "a b.": "a-b", strings.Repeat("a", 300): strings.Repeat("a", 50),
	} {
		got := safeDir(in)
		assert.Equal(t, want, got, "%q", in)
		assert.NoError(t, store.CheckDir(got))
		assert.Equal(t, got, safeDir(got), "stays as it is")
	}
}

func TestSameNamesDoNotShare(t *testing.T) {
	s := newSite(t)
	for i, name := range []string{"ann", "Ann", "../ann", "\uff41nn"} {
		_, status, _ := s.signIn(fmt.Sprint(i), name)
		assert.Equal(t, 200, status)
	}
	for i, dir := range []string{"ann", "ann-2", "ann-3", "ann-4"} {
		assert.Equal(t, dir, s.account(fmt.Sprint(i)).Dir)
		assert.DirExists(t, filepath.Join(s.library, dir))
	}
}

func TestManyFirstSignInsAtOnce(t *testing.T) {
	s := newSite(t)
	var all sync.WaitGroup
	for i := range 20 {
		all.Go(func() {
			_, err := s.accountOf(context.Background(), person{subject: fmt.Sprint(i / 2), username: "ann"})
			assert.NoError(t, err)
		})
	}
	all.Wait()
	assert.Equal(t, 10, s.accounts())
	dirs, err := os.ReadDir(s.library)
	require.NoError(t, err)
	assert.Len(t, dirs, 10)
}

func TestExistingFolderIsNotInherited(t *testing.T) {
	for _, there := range []string{"ann", "ANN"} {
		s := newSite(t)
		require.NoError(t, os.Mkdir(filepath.Join(s.library, there), 0o700))
		c, status, body := s.signIn("sub-1", "ann")
		assert.Equal(t, 403, status)
		assert.Contains(t, body, "sub-1", "the person can tell the operator what to link")
		assert.Contains(t, body, s.p.URL)
		assert.Contains(t, s.log.String(), "--accounts")
		assert.NotContains(t, s.log.String(), "sub-1")
		status, _ = s.get(c, "/x")
		assert.Equal(t, 401, status)
		assert.Zero(t, s.accounts())

		// The operator links it.
		s.cfg.Links = []Link{{Issuer: s.p.URL, Subject: "sub-1", Dir: there, ReadOnly: true}}
		require.NoError(t, s.restart())
		_, status, _ = s.signIn("sub-1", "ann")
		assert.Equal(t, 200, status)
		a := s.account("sub-1")
		assert.Equal(t, there, a.Dir)
		assert.True(t, a.ReadOnly)
	}
}

func TestLinks(t *testing.T) {
	s := newSite(t)
	s.signIn("ann", "ann")
	link := func(sub, dir string) Link { return Link{Issuer: s.p.URL, Subject: sub, Dir: dir} }

	// A folder that is promised to someone is not for others, even before it is there.
	s.cfg.Links = []Link{link("bob", "Bob")}
	require.NoError(t, s.restart())
	_, status, _ := s.signIn("eve", "bob")
	assert.Equal(t, 403, status)
	_, status, _ = s.signIn("bob", "bob")
	assert.Equal(t, 403, status, "the folder is not there, so the disk may be missing or the name wrong")
	assert.Equal(t, 1, s.accounts())
	require.NoError(t, os.Symlink("ann", filepath.Join(s.library, "Bob")))
	_, status, _ = s.signIn("bob", "bob")
	assert.Equal(t, 403, status, "a symlink to another's folder")

	// An account from before is moved, and stays read-only when its entry goes.
	require.NoError(t, os.Mkdir(filepath.Join(s.library, "designs"), 0o700))
	s.cfg.Links = []Link{{Issuer: s.p.URL, Subject: "ann", Dir: "designs", ReadOnly: true}}
	require.NoError(t, s.restart())
	assert.Equal(t, "designs", s.account("ann").Dir)
	assert.True(t, s.account("ann").ReadOnly)
	s.cfg.Links = nil
	require.NoError(t, s.restart())
	s.signIn("ann", "ann")
	assert.Equal(t, "designs", s.account("ann").Dir)
	assert.True(t, s.account("ann").ReadOnly)

	for name, bad := range map[string][]Link{
		"another's":  {link("eve", "Designs")},
		"twice":      {link("eve", "x"), link("bob", "X")},
		"one person": {link("eve", "x"), link("eve", "y")},
		"nested":     {link("eve", "designs/x")},
		"root":       {link("eve", ".")},
		"no subject": {link("", "x")},
		"no issuer":  {{Subject: "eve", Dir: "x"}},
	} {
		s.cfg.Links = bad
		assert.Error(t, s.restart(), name)
	}
}

func TestReadLinks(t *testing.T) {
	got, err := ReadLinks(strings.NewReader("- issuer: https://id.example\n  subject: 1234\n  dir: ann\n  readonly: true\n- {issuer: i, subject: s, dir: bob}\n"))
	require.NoError(t, err)
	assert.Equal(t, []Link{{"https://id.example", "1234", "ann", true}, {"i", "s", "bob", false}}, got)
	got, err = ReadLinks(strings.NewReader("# nobody yet\n"))
	assert.NoError(t, err)
	assert.Empty(t, got)
	for _, bad := range []string{"- {issuer: i, subject: s, dir: d, read-only: true}", "issuer: i", "- {issuer: i, subject: s, dir: d}\n---\n- {issuer: i, subject: t, dir: e}"} {
		_, err = ReadLinks(strings.NewReader(bad))
		assert.Error(t, err, bad)
	}
}

func TestSessionLife(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("ann", "ann")
	s.now = s.now.Add(7*day - time.Second)
	status, _ := s.get(c, "/x")
	assert.Equal(t, 200, status)
	require.NoError(t, s.restart())
	status, _ = s.get(c, "/x")
	assert.Equal(t, 200, status, "a restart signs nobody out")
	s.now = s.now.Add(time.Second)
	status, _ = s.get(c, "/x")
	assert.Equal(t, 401, status, "use does not make it longer")
}

func TestTokens(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("ann", "ann")
	read, write := s.token("ann", false, time.Time{}), s.token("ann", true, s.now.Add(time.Hour))
	assert.Regexp(t, `^fcl_[A-Z2-7]{52}$`, read)
	_, body := s.bearer(read)
	assert.Contains(t, body, "ann write=false token=true")
	_, body = s.bearer(write)
	assert.Contains(t, body, "ann write=true token=true")

	mine, err := s.st.Tokens(t.Context(), s.account("ann").ID)
	require.NoError(t, err)
	require.Len(t, mine, 2)
	for _, k := range mine {
		assert.True(t, k.Used.Equal(s.now), "last use")
	}

	s.now = s.now.Add(time.Hour)
	status, _ := s.bearer(write)
	assert.Equal(t, 401, status, "expired")
	for _, k := range mine {
		require.NoError(t, s.st.DeleteToken(t.Context(), s.account("ann").ID, k.ID))
	}
	status, _ = s.bearer(read)
	assert.Equal(t, 401, status, "deleted")

	// A request with a token is only ever the token's, also when its browser is signed in.
	for _, h := range []string{"Bearer " + read, "Bearer fcl_", "Bearer", "", "Basic YTpi", read} {
		status, _ = s.do(c, "GET", "/x", "Authorization", h)
		assert.Equal(t, 401, status, h)
	}
	u, _ := url.Parse(s.URL)
	status, _ = s.bearer(c.Jar.Cookies(u)[0].Value)
	assert.Equal(t, 401, status, "a session's key is not a token")
	assert.NotContains(t, s.log.String(), "fcl_")

	id := s.account("ann").ID
	for _, name := range []string{"", " ", strings.Repeat("x", 101), "a\nb", "\xff"} {
		_, err = s.NewToken(t.Context(), id, name, false, time.Time{})
		assert.ErrorIs(t, err, ErrInvalid, "%q", name)
	}
	_, err = s.NewToken(t.Context(), id, "x", false, s.now)
	assert.ErrorIs(t, err, ErrInvalid)
	_, err = s.NewToken(t.Context(), "nobody", "x", false, time.Time{})
	assert.ErrorIs(t, err, store.ErrNotFound)
}

func TestTokenNeedsItsOwnerToSignIn(t *testing.T) {
	s := newSite(t)
	s.signIn("ann", "ann")
	secret := s.token("ann", true, time.Time{})
	s.now = s.now.Add(90*day - time.Second)
	status, _ := s.bearer(secret)
	assert.Equal(t, 200, status)
	s.now = s.now.Add(time.Second)
	status, _ = s.bearer(secret)
	assert.Equal(t, 401, status, "using it does not count as signing in")
	s.signIn("ann", "ann")
	status, _ = s.bearer(secret)
	assert.Equal(t, 200, status)
}

func TestDisable(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("ann", "ann")
	secret := s.token("ann", true, time.Time{})
	a := s.account("ann")
	require.NoError(t, s.st.SetDisabled(t.Context(), a.ID, true))
	disabled := func() {
		t.Helper()
		status, _ := s.get(c, "/x")
		assert.Equal(t, 401, status)
		status, _ = s.bearer(secret)
		assert.Equal(t, 401, status)
	}
	disabled()
	s.now = s.now.Add(time.Hour)
	_, status, body := s.signIn("ann", "ann")
	assert.Equal(t, 403, status)
	assert.Contains(t, body, "disabled")
	assert.True(t, s.account("ann").LastSignIn.Equal(a.LastSignIn))
	_, err := s.NewToken(t.Context(), a.ID, "x", false, time.Time{})
	assert.ErrorIs(t, err, store.ErrNotFound)
	assert.ErrorIs(t, s.st.AddSession(t.Context(), a.ID, sha256.Sum256(nil), s.now.Add(day)), store.ErrNotFound, "a sign-in that was under way")

	require.NoError(t, s.st.SetDisabled(t.Context(), a.ID, false))
	disabled() // they ended; they were not only stopped
	_, status, _ = s.signIn("ann", "ann")
	assert.Equal(t, 200, status)
}

// Nobody can check any more what an account of another provider may do.
func TestAnotherIssuersAccounts(t *testing.T) {
	s := newSite(t)
	c, _, _ := s.signIn("ann", "ann")
	secret := s.token("ann", true, time.Time{})
	s.cfg.Issuer = "https://new.example"
	require.NoError(t, s.restart())
	status, _ := s.get(c, "/x")
	assert.Equal(t, 401, status)
	status, _ = s.bearer(secret)
	assert.Equal(t, 401, status)
}

func localConfig(s *site) Config {
	return Config{LocalUser: "ann", Listen: "127.0.0.1:8080", Library: s.library}
}

func TestLocalUser(t *testing.T) {
	s := newSite(t)
	require.NoError(t, os.Mkdir(filepath.Join(s.library, "ann"), 0o700))
	s.cfg = localConfig(s)
	require.NoError(t, s.restart())
	assert.Contains(t, s.log.String(), `"level":"warn"`)
	require.NoError(t, s.restart(), "again, with the same account")
	assert.Equal(t, 1, s.accounts())
	_, body := s.get(s.Client(), "/x")
	assert.Equal(t, "ann write=true token=false local=true at /x", body)
	_, body = s.get(s.Client(), "/login?next=/y")
	assert.Contains(t, body, "local=true at /y")
	status, _ := s.get(s.Client(), CallbackPath)
	assert.Equal(t, 404, status)

	all, err := s.st.Accounts(t.Context())
	require.NoError(t, err)
	secret, err := s.NewToken(t.Context(), all[0].ID, "x", false, time.Time{})
	require.NoError(t, err)
	_, body = s.bearer(secret)
	assert.Contains(t, body, "write=false token=true local=true")

	ask := func(host string, header ...string) bool {
		r := httptest.NewRequest("POST", "/x", nil)
		r.Host = host
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		_, ok := s.Identify(r)
		return ok
	}
	for _, host := range []string{"127.0.0.1:8080", "localhost:8080", "LOCALHOST", "[::1]:8080", "127.0.0.1"} {
		assert.True(t, ask(host), host)
	}
	for _, host := range []string{"evil.example:8080", "127.0.0.1.evil.example", "localhost.evil.example", "192.168.1.2:8080", "0.0.0.0:8080", "", ":8080"} {
		assert.False(t, ask(host), host)
	}
	assert.False(t, ask("127.0.0.1:8080", "Sec-Fetch-Site", "cross-site"), "a form on another site")
	assert.False(t, ask("127.0.0.1:8080", "Origin", "https://evil.example"))

	require.NoError(t, s.st.SetDisabled(t.Context(), all[0].ID, true))
	assert.False(t, ask("127.0.0.1:8080"))
	assert.Error(t, s.restart())
}

func TestLocalUserKeepsOffOthersFolders(t *testing.T) {
	s := newSite(t)
	s.signIn("ann", "ann")
	s.cfg = localConfig(s)
	assert.ErrorIs(t, s.restart(), store.ErrDirTaken)
	s.cfg.LocalUser = "new"
	require.NoError(t, s.restart())
	assert.DirExists(t, filepath.Join(s.library, "new"))
}

func TestConfig(t *testing.T) {
	s := newSite(t)
	good := s.cfg
	for name, change := range map[string]func(*Config){
		"nothing":        func(c *Config) { *c = Config{Library: c.Library} },
		"no client":      func(c *Config) { c.ClientID = "" },
		"no secret":      func(c *Config) { c.ClientSecret = "" },
		"no claim":       func(c *Config) { c.GroupsClaim = "" },
		"no public URL":  func(c *Config) { c.PublicURL = "" },
		"path":           func(c *Config) { c.PublicURL = "https://x.example/a" },
		"plain http":     func(c *Config) { c.PublicURL = "http://x.example" },
		"no scheme":      func(c *Config) { c.PublicURL = "x.example" },
		"issuer by http": func(c *Config) { c.Issuer = "http://id.example" },
	} {
		s.cfg = good
		change(&s.cfg)
		assert.Error(t, s.restart(), name)
	}
	s.cfg = good
	s.cfg.PublicURL = "https://x.example/"
	assert.NoError(t, s.restart())

	for name, change := range map[string]func(*Config){
		"all addresses": func(c *Config) { c.Listen = ":8080" },
		"zero":          func(c *Config) { c.Listen = "0.0.0.0:8080" },
		"v6 zero":       func(c *Config) { c.Listen = "[::]:8080" },
		"network":       func(c *Config) { c.Listen = "192.168.1.2:8080" },
		"a name":        func(c *Config) { c.Listen = "x.example:8080" },
		"no address":    func(c *Config) { c.Listen = "" },
		"issuer":        func(c *Config) { c.Issuer = "https://id.example" },
		"client":        func(c *Config) { c.ClientID = "x" },
		"secret":        func(c *Config) { c.ClientSecret = "x" },
		"group":         func(c *Config) { c.Group = "x" },
		"public URL":    func(c *Config) { c.PublicURL = "https://x.example" },
		"links":         func(c *Config) { c.Links = []Link{{"i", "s", "d", false}} },
		"unsafe name":   func(c *Config) { c.LocalUser = "../ann" },
		"upper case":    func(c *Config) { c.LocalUser = "Ann" },
	} {
		s.cfg = localConfig(s)
		change(&s.cfg)
		assert.Error(t, s.restart(), name)
	}
	assert.Zero(t, s.accounts())
	s.cfg = localConfig(s)
	s.cfg.Listen = "[::1]:0"
	assert.NoError(t, s.restart())
}

func TestProviderIsAway(t *testing.T) {
	s := newSite(t)
	s.p.Close()
	status, _ := s.get(s.browser(), "/login")
	assert.Equal(t, 503, status)
}
