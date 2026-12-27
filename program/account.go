package program

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// databaseName is the database's file in the data directory.
const databaseName = "librarian.db"

// Account has the operator's commands. They work while the server runs.
type Account struct {
	Data Dir `env:"FCL_DATA" required:"" help:"The server's data directory"`

	List        AccountList    `cmd:"" help:"List the accounts, with their folders"`
	Disable     AccountDisable `cmd:"" help:"End an account's sessions and delete its tokens at once, and refuse its sign-in"`
	Enable      AccountEnable  `cmd:"" help:"Let a disabled account sign in again. It needs new tokens"`
	AcceptEmpty AcceptEmpty    `cmd:"" help:"Accept that an account's folder is empty, and empty its list of designs"`
}

func (a *Account) open() (*store.Store, error) {
	return store.OpenAsItIs(filepath.Join(string(a.Data), databaseName))
}

// with runs f for the account with a folder.
func (a *Account) with(ctx context.Context, dir string, f func(*store.Store, store.Account) error) error {
	st, err := a.open()
	if err != nil {
		return err
	}
	defer st.Close()
	accounts, err := st.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, x := range accounts {
		if x.Dir == dir {
			return f(st, x)
		}
	}
	return errors.New("no account has that folder; see account list")
}

// AccountList lists the accounts.
type AccountList struct{}

// Run prints one line for each account.
func (*AccountList) Run(ctx context.Context, parent *Account) error {
	st, err := parent.open()
	if err != nil {
		return err
	}
	defer st.Close()
	accounts, err := st.Accounts(ctx)
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "FOLDER\tNAME\tSTATE\tLAST SIGN-IN\tISSUER\tSUBJECT\tID")
	for _, a := range accounts {
		state, last := "active", "never"
		if a.ReadOnly {
			state = "read-only"
		}
		if a.Disabled {
			state = "disabled"
		}
		if !a.LastSignIn.IsZero() {
			last = a.LastSignIn.Format(time.DateTime)
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", a.Dir, a.Name, state, last, a.Issuer, a.Subject, a.ID)
	}
	return w.Flush()
}

// AccountDisable disables an account.
type AccountDisable struct {
	Name string `arg:"" help:"The account's folder, as 'account list' shows it"`
}

// Run disables the account.
func (d *AccountDisable) Run(ctx context.Context, parent *Account) error {
	return parent.with(ctx, d.Name, func(st *store.Store, a store.Account) error {
		return st.SetDisabled(ctx, a.ID, true)
	})
}

// AccountEnable enables an account.
type AccountEnable struct {
	Name string `arg:"" help:"The account's folder, as 'account list' shows it"`
}

// Run enables the account.
func (e *AccountEnable) Run(ctx context.Context, parent *Account) error {
	return parent.with(ctx, e.Name, func(st *store.Store, a store.Account) error {
		return st.SetDisabled(ctx, a.ID, false)
	})
}

// AcceptEmpty empties the index of an account whose folder is empty.
type AcceptEmpty struct {
	Name    string `arg:"" help:"The account's folder, as 'account list' shows it"`
	Library Dir    `env:"FCL_LIBRARY" required:"" help:"Folder with everyone's folders"`
}

// Help is the longer text for --help.
func (AcceptEmpty) Help() string {
	return `The server keeps the list of designs when a folder is suddenly empty, as a disk may only be missing. Use this if the files were really removed. First make sure that the disk is there.

The designs' tags are kept for 90 days and return if the files do, except "public": those tags are lost, and the owner must add them again. The server notices within a minute.`
}

// Run checks the folder and empties the index.
func (e *AcceptEmpty) Run(ctx context.Context, parent *Account) error {
	return parent.with(ctx, e.Name, func(st *store.Store, a store.Account) error {
		look := func() error {
			empty, err := library.New(string(e.Library), st, log.Logger).Empty(ctx, a)
			if err != nil {
				return fmt.Errorf("the folder can't be read, so nothing was changed: %w", err)
			}
			if !empty {
				return errors.New("the folder is not empty, so nothing was changed")
			}
			return nil
		}
		had, err := st.Entries(ctx, a.ID)
		if err != nil {
			return err
		}
		// Once before, as the server can't write during the second look, and a full folder takes long.
		if err := look(); err != nil {
			return err
		}
		return st.EmptyIndex(ctx, a.ID, had, look)
	})
}
