package program

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/deweysasser/freecad-librarian/internal/work"
)

// RetryFailed forgets that conversions have failed.
type RetryFailed struct {
	Data Dir `env:"FCL_DATA" required:"" help:"The server's data directory"`
}

// Help is the longer text for --help.
func (RetryFailed) Help() string {
	return `A design that could not be converted, or took too long, is not tried again by itself. After a converter that was broken has been repaired, stop the server, run this, and start the server again.`
}

// Run removes the failures from the cache.
func (r *RetryFailed) Run() error {
	if _, err := os.Stat(filepath.Join(string(r.Data), databaseName)); err != nil {
		return fmt.Errorf("--data: there is no database of a server: %w", err)
	}
	unlock, err := lock(filepath.Join(string(r.Data), "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	n, err := work.ForgetFailures(filepath.Join(string(r.Data), "cache"))
	fmt.Printf("%d failures are forgotten. The server tries them again when it starts.\n", n)
	return err
}
