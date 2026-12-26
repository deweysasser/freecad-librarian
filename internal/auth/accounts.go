package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// localIssuer is the issuer of LocalUser's account. No provider has it, as it is not an address.
const localIssuer = "local-user"

// Link is the operator's word that a person has a folder that exists.
type Link struct {
	Issuer   string
	Subject  string
	Dir      string
	ReadOnly bool `yaml:"readonly"` // the app must not write there
}

// ReadLinks reads the file for --accounts: a YAML list with issuer, subject, dir and readonly.
func ReadLinks(r io.Reader) ([]Link, error) {
	var links []Link
	d := yaml.NewDecoder(r)
	d.KnownFields(true) // a misspelt readonly must not go unnoticed
	if err := d.Decode(&links); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if err := d.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("it must hold one list and nothing after it")
	}
	return links, nil
}

// link checks Links and gives the accounts there are their folders, all or none. An account that
// has lost its entry stays as it was.
func (a *Auth) link(ctx context.Context) error {
	if len(a.cfg.Links) == 0 {
		return nil
	}
	// These errors leave out who it is, as they end up in the log.
	bad := func(i int, err error) error { return fmt.Errorf("--accounts: entry %d: %w", i+1, err) }
	accounts, err := a.st.Accounts(ctx)
	if err != nil {
		return err
	}
	type key struct{ issuer, subject string }
	has := map[key]string{}
	for _, x := range accounts {
		has[key{x.Issuer, x.Subject}] = x.Dir
	}
	people := map[key]bool{}
	var links []store.Link
	for i, l := range a.cfg.Links {
		if l.Issuer == "" || l.Subject == "" {
			return bad(i, errors.New("it needs an issuer and a subject"))
		}
		if err := store.CheckDir(l.Dir); err != nil {
			return bad(i, err)
		}
		k := key{l.Issuer, l.Subject}
		if people[k] {
			return bad(i, errors.New("an earlier entry has the same person"))
		}
		people[k] = true
		if l.Issuer != a.issuer {
			a.log.Warn().Int("entry", i+1).Msg("An entry of --accounts is for another issuer than --oidc-issuer")
		}
		if dir, there := has[k]; there && dir != l.Dir {
			if err := a.haveFolder(l.Dir); err != nil {
				return bad(i, err)
			}
		}
		links = append(links, store.Link(l))
	}
	err = a.st.LinkAccounts(ctx, links)
	var at *store.LinkError
	if !errors.As(err, &at) {
		return err
	}
	if at.Holder != "" && at.Holder != a.issuer {
		return bad(at.Entry, errors.New("an account of another issuer than --oidc-issuer has this folder. To free it, add an entry that gives that account another folder that exists; 'account list' shows its issuer and subject"))
	}
	return bad(at.Entry, at.Err)
}

// haveFolder makes sure that a folder is in the library, and is not a symlink to another.
func (a *Auth) haveFolder(dir string) error {
	root, err := os.OpenRoot(a.cfg.Library)
	if err != nil {
		return err
	}
	defer root.Close()
	if !isFolder(root, dir) {
		return errNoFolder
	}
	return nil
}

var errNoFolder = errors.New("there is no such folder in the library, or it is a symlink")

func isFolder(root *os.Root, dir string) bool {
	info, err := root.Lstat(dir)
	return err == nil && info.IsDir()
}

// person is someone the identity provider has vouched for.
type person struct {
	subject  string
	username string // preferred_username; it may be anything
}

// refusal is a reason not to let someone in: Error for the log, and show for that person.
type refusal struct{ reason, show string }

func (r refusal) Error() string { return r.reason }

// accountOf finds the account of a person who signs in, or makes one with a folder.
func (a *Auth) accountOf(ctx context.Context, p person) (store.Account, error) {
	a.first.Lock()
	defer a.first.Unlock()
	name := displayName(p.username)
	had, err := a.st.AccountBySubject(ctx, a.issuer, p.subject)
	if err == nil {
		err = a.st.SignedIn(ctx, had.ID, name)
		if errors.Is(err, store.ErrNotFound) {
			return store.Account{}, refusal{"the account is disabled", "Your account is disabled."}
		}
		return had, err
	}
	if !errors.Is(err, store.ErrNotFound) {
		return store.Account{}, err
	}

	root, err := os.OpenRoot(a.cfg.Library)
	if err != nil {
		return store.Account{}, err
	}
	defer root.Close()
	made := store.Account{Issuer: a.issuer, Subject: p.subject, Name: name, LastSignIn: a.st.Now()}
	for _, l := range a.cfg.Links {
		if l.Issuer != a.issuer || l.Subject != p.subject {
			continue
		}
		if !isFolder(root, l.Dir) {
			return store.Account{}, refusal{"the folder that --accounts names for this person is not a folder in the library",
				"Your folder is missing. Tell the operator."}
		}
		made.Dir, made.ReadOnly = l.Dir, l.ReadOnly
		return a.st.CreateAccount(ctx, made)
	}
	if made.Dir, err = a.newDir(ctx, root, p); err != nil {
		return store.Account{}, err
	}
	return a.createWithDir(ctx, root, made)
}

// createWithDir makes the folder and then the account. The folder must be new: Mkdir fails if
// something has the name by now.
func (a *Auth) createWithDir(ctx context.Context, root *os.Root, made store.Account) (store.Account, error) {
	if err := root.Mkdir(made.Dir, 0o770); err != nil {
		return store.Account{}, withoutPath(err)
	}
	created, err := a.st.CreateAccount(ctx, made)
	if err != nil {
		// Otherwise the next try would find a folder that is nobody's. This removes only an empty one.
		return store.Account{}, errors.Join(err, withoutPath(root.Remove(made.Dir)))
	}
	return created, nil
}

// withoutPath is an error without the path it is about, which does not belong in a log.
func withoutPath(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}

// newDir chooses a new folder for a person. A folder that another account has gives way to
// "name-2" and so on. One that is there but nobody's, or promised to someone else, is refused,
// or its files would go to whoever picks its name first.
func (a *Auth) newDir(ctx context.Context, root *os.Root, p person) (string, error) {
	accounts, err := a.st.Accounts(ctx)
	if err != nil {
		return "", err
	}
	owned := map[string]bool{}
	for _, x := range accounts {
		owned[store.DirKey(x.Dir)] = true
	}
	kept := map[string]bool{}
	for _, l := range a.cfg.Links {
		kept[store.DirKey(l.Dir)] = true
	}
	there, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return "", err
	}
	for _, d := range there {
		kept[store.DirKey(d.Name())] = true
	}
	base := safeDir(p.username)
	dir := base
	for n := 2; owned[dir]; n++ {
		dir = fmt.Sprintf("%s-%d", base, n)
	}
	if kept[dir] {
		return "", refusal{
			"a folder with this person's name is there and belongs to no account; to let them in, link it with the --accounts option (the page they see has the issuer and subject to put there)",
			fmt.Sprintf("There is a folder %q already, and it is not linked to you. If it is yours, ask the operator to link it, and send them this:\n\nissuer: %s\nsubject: %s", dir, a.issuer, p.subject),
		}
	}
	return dir, nil
}

// safeDir makes a folder's name of any text: lower-case ASCII letters, digits, "-", "_" and ".",
// which every file system and Unicode form agrees on. It is its own store.DirKey.
func safeDir(s string) string {
	s = strings.ToLower(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) { // accents, which NFKD has split off
			return -1
		}
		return r
	}, norm.NFKD.String(s)))
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
	}), "-")
	const ends = "-_."
	s = strings.Trim(s, ends)
	s = strings.TrimRight(s[:min(len(s), 50)], ends)
	if s == "" {
		return "user"
	}
	return s
}

// displayName is a name that is safe to show, also in a terminal.
func displayName(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) || r == unicode.ReplacementChar {
			return -1
		}
		return r
	}, s))
	if r := []rune(s); len(r) > 100 {
		s = string(r[:100])
	}
	if s == "" {
		return "user"
	}
	return s
}

// startLocal signs LocalUser in for every request. Naming the user on the command line is the
// operator's word that the folder of that name is theirs, so it may exist already.
func (a *Auth) startLocal(ctx context.Context) error {
	c := a.cfg
	host, _, err := net.SplitHostPort(c.Listen)
	ip, notIP := netip.ParseAddr(host) // a name may lead elsewhere, "localhost" too
	if err != nil || notIP != nil || !ip.IsLoopback() {
		return errors.New("--local-user lets everyone in who can connect, so the server must listen on 127.0.0.1:PORT")
	}
	if c.Issuer != "" || c.ClientID != "" || c.ClientSecret != "" || c.Group != "" || c.GroupsClaim != "" || c.PublicURL != "" || len(c.Links) > 0 {
		return errors.New("--local-user is only for trying this out, and can't be combined with OIDC settings, --public-url or --accounts")
	}
	if c.LocalUser != safeDir(c.LocalUser) {
		return fmt.Errorf("--local-user is a folder's name too: use one like %q", safeDir(c.LocalUser))
	}
	a.issuer = localIssuer
	who, err := a.st.AccountBySubject(ctx, localIssuer, c.LocalUser)
	if errors.Is(err, store.ErrNotFound) {
		who, err = a.newLocal(ctx)
	} else if err == nil && who.Disabled {
		err = errors.New("the account for --local-user is disabled")
	} else if err == nil {
		err = a.st.SignedIn(ctx, who.ID, c.LocalUser) // or its tokens would stop
	}
	if err != nil {
		return err
	}
	a.local = who.ID
	a.log.Warn().Msg("--local-user is set: everyone who can connect to this machine's own address is signed in without a password. Use it only to try this out, and never put a proxy in front of it: others would come in through that")
	return nil
}

func (a *Auth) newLocal(ctx context.Context) (store.Account, error) {
	root, err := os.OpenRoot(a.cfg.Library)
	if err != nil {
		return store.Account{}, err
	}
	defer root.Close()
	made := store.Account{Issuer: localIssuer, Subject: a.cfg.LocalUser, Name: a.cfg.LocalUser, Dir: a.cfg.LocalUser, LastSignIn: a.st.Now()}
	info, err := root.Lstat(made.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return a.createWithDir(ctx, root, made)
	}
	if err == nil && !info.IsDir() {
		err = errors.New("--local-user: that name in the library is not a folder")
	}
	if err != nil {
		return store.Account{}, err
	}
	return a.st.CreateAccount(ctx, made)
}
