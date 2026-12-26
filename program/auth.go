package program

import (
	"cmp"
	"fmt"
	"os"

	"github.com/deweysasser/freecad-librarian/internal/auth"
)

// AuthSettings are the flags that say who may come in, for the command that serves.
type AuthSettings struct {
	OIDCIssuer      string `name:"oidc-issuer" group:"Sign-in" help:"Address of the identity provider"`
	OIDCClientID    string `name:"oidc-client-id" group:"Sign-in" help:"This program's ID there. Its secret comes from OIDC_CLIENT_SECRET in the environment"`
	OIDCGroup       string `name:"oidc-group" group:"Sign-in" help:"Only people in this group may sign in. Who leaves it can use an open session for up to 7 days, and tokens until 90 days after their last sign-in; 'account disable' ends both at once"`
	OIDCGroupsClaim string `name:"oidc-groups-claim" group:"Sign-in" help:"Claim that lists a person's groups (default: groups)"`
	PublicURL       string `name:"public-url" group:"Sign-in" help:"Address that browsers use for this server, like https://designs.example.org. The provider must allow it with /oidc/callback added"`
	Accounts        string `name:"accounts" type:"existingfile" group:"Sign-in" help:"YAML list that links people to folders that exist: issuer, subject, dir, and readonly if the folder must not be written to. It is read at the start"`
	DevUser         string `name:"dev-user" group:"Sign-in" help:"For trying this out: everyone is this user, without a sign-in. Works only on a loopback address and without the other sign-in settings"`
}

// Config is for auth.New, which checks it. listen is the server's address, and library the folder
// with everyone's folders.
func (s AuthSettings) Config(listen, library string) (auth.Config, error) {
	c := auth.Config{
		Issuer: s.OIDCIssuer, ClientID: s.OIDCClientID, ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
		Group: s.OIDCGroup, GroupsClaim: s.OIDCGroupsClaim, PublicURL: s.PublicURL,
		DevUser: s.DevUser, Listen: listen, Library: library,
	}
	if s.DevUser == "" {
		c.GroupsClaim = cmp.Or(c.GroupsClaim, "groups")
	}
	if s.Accounts == "" {
		return c, nil
	}
	f, err := os.Open(s.Accounts)
	if err != nil {
		return auth.Config{}, err
	}
	defer f.Close()
	if c.Links, err = auth.ReadLinks(f); err != nil {
		return auth.Config{}, fmt.Errorf("--accounts: %w", err)
	}
	return c, nil
}
