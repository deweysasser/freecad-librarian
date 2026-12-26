package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

const tokenPrefix = "fcl_"

// maxYears is how long a token with an end may last. Far beyond it, a time can't be stored.
const maxYears = 10

// ErrInvalid means that a token can't be made as asked. The error says why, for the asker.
var ErrInvalid = errors.New("can't make this token")

// NewToken makes a token for an account and gives its secret, which can't be read again. A zero
// expires means never. Only a browser's request may lead here: see Who.Token.
func (a *Auth) NewToken(ctx context.Context, account, name string, write bool, expires time.Time) (secret string, err error) {
	name = strings.TrimSpace(name)
	odd := func(r rune) bool { return !unicode.IsPrint(r) }
	if name == "" || utf8.RuneCountInString(name) > 100 || !utf8.ValidString(name) || strings.ContainsFunc(name, odd) {
		return "", fmt.Errorf("%w: it needs a name of up to 100 characters", ErrInvalid)
	}
	if !expires.IsZero() && !expires.After(a.st.Now()) {
		return "", fmt.Errorf("%w: it would have expired already", ErrInvalid)
	}
	if expires.After(a.st.Now().AddDate(maxYears, 0, 0)) {
		return "", fmt.Errorf("%w: it must expire within %d years, or never", ErrInvalid, maxYears)
	}
	secret = tokenPrefix + rand.Text() + rand.Text()
	if _, err := a.st.AddToken(ctx, account, sha256.Sum256([]byte(secret)), store.Token{Name: name, Write: write, Expires: expires}); err != nil {
		return "", err
	}
	return secret, nil
}

// byToken finds whose token a request's Authorization headers hold.
func (a *Auth) byToken(ctx context.Context, headers []string) (owner store.Account, write bool, err error) {
	if len(headers) != 1 {
		return owner, false, store.ErrNotFound
	}
	scheme, secret, _ := strings.Cut(headers[0], " ")
	if !strings.EqualFold(scheme, "Bearer") || !strings.HasPrefix(secret, tokenPrefix) {
		return owner, false, store.ErrNotFound
	}
	owner, t, err := a.st.TokenAccount(ctx, sha256.Sum256([]byte(secret)))
	if err != nil {
		return store.Account{}, false, err
	}
	if a.st.Now().Sub(t.Used) >= time.Minute { // not at every request, as each is a write
		if err := a.st.TokenUsed(ctx, t.ID); err != nil && ctx.Err() == nil {
			a.log.Err(err).Msg("Can't record the use of a token")
		}
	}
	return owner, t.Write, nil
}
