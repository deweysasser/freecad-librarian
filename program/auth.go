package program

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/alecthomas/kong"

	"github.com/deweysasser/freecad-librarian/internal/auth"
)

// AuthSettings are the flags that say who may come in, for the command that serves. Each may
// come from the environment instead, and a flag wins.
type AuthSettings struct {
	OIDCIssuer      NotBlank `name:"oidc-issuer" env:"FCL_OIDC_ISSUER" group:"Sign-in" help:"Address of the identity provider"`
	OIDCClientID    string   `name:"oidc-client-id" env:"FCL_OIDC_CLIENT_ID" group:"Sign-in" help:"This program's ID there. Its secret comes from OIDC_CLIENT_SECRET in the environment"`
	OIDCGroup       *string  `name:"oidc-group" env:"FCL_OIDC_GROUP" group:"Sign-in" help:"Only people in this group may sign in. Who leaves it can use an open session for up to 7 days, and tokens until 90 days after their last sign-in; 'account disable' ends both at once"`
	OIDCGroupsClaim string   `name:"oidc-groups-claim" env:"FCL_OIDC_GROUPS_CLAIM" group:"Sign-in" help:"Claim that lists a person's groups (default: groups)"`
	PublicURL       NotBlank `name:"public-url" env:"FCL_PUBLIC_URL" group:"Sign-in" help:"Address that browsers use for this server, like https://designs.example.org. The provider must allow it with /oidc/callback added"`
	Accounts        NotBlank `name:"accounts" env:"FCL_ACCOUNTS" group:"Sign-in" help:"YAML list that links people to folders that exist: issuer, subject, dir, and readonly if the folder must not be written to. It is read at the start"`
	LocalUser       string   `name:"local-user" env:"FCL_LOCAL_USER" group:"Sign-in" help:"For trying this out: everyone is this user, without a sign-in. Works only on a loopback address and without the other sign-in settings"`
}

// Config is for auth.New, which checks it. listen is the server's address, and library the folder
// with everyone's folders.
func (s AuthSettings) Config(listen, library string) (auth.Config, error) {
	group := ""
	if s.OIDCGroup != nil {
		if group = *s.OIDCGroup; strings.TrimSpace(group) == "" {
			return auth.Config{}, errors.New("--oidc-group or FCL_OIDC_GROUP is empty. Leave it out to let everyone in whom the identity provider knows")
		}
	}
	c := auth.Config{
		Issuer: string(s.OIDCIssuer), ClientID: given(s.OIDCClientID), ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
		Group: group, GroupsClaim: given(s.OIDCGroupsClaim), PublicURL: string(s.PublicURL),
		LocalUser: given(s.LocalUser), Listen: listen, Library: library,
	}
	if c.LocalUser == "" {
		c.GroupsClaim = cmp.Or(c.GroupsClaim, "groups")
	}
	if s.Accounts == "" {
		return c, nil
	}
	f, err := os.Open(kong.ExpandPath(string(s.Accounts)))
	if err != nil {
		return auth.Config{}, fmt.Errorf("--accounts: %w", err)
	}
	defer f.Close()
	if c.Links, err = auth.ReadLinks(f); err != nil {
		return auth.Config{}, fmt.Errorf("--accounts: %w", err)
	}
	return c, nil
}
