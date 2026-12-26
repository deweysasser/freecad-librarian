package library

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// maxWatched is how many folders of one account are watched, so that it leaves some of the
// system's watches to others. The rescan finds what happens in the rest.
const maxWatched = 10_000

// run looks at the folder whenever something happens in it, and now and then without that.
func (f *follower) run(ctx context.Context) {
	defer close(f.done)
	defer f.stop()
	var events chan fsnotify.Event
	var lost chan error
	if !f.l.deaf {
		w, err := fsnotify.NewWatcher()
		if err != nil {
			f.l.cannotWatch(err)
		} else {
			defer w.Close()
			f.watcher, events, lost = w, w.Events, w.Errors
		}
	}

	timer := time.NewTimer(0)
	defer timer.Stop()
	var due, earliest time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			due = time.Now().Add(f.scan(ctx, time.Now()))
			// Looking at a very large folder must not become all this does.
			earliest = time.Now().Add(10 * f.looked)
			if due.Before(earliest) {
				due = earliest
			}
			timer.Reset(time.Until(due))
			continue
		case e := <-events:
			if ignored(filepath.Base(e.Name)) {
				continue
			}
		case <-lost: // too many events at once
		case <-f.woken:
		}
		soon := time.Now().Add(f.l.pace.debounce)
		if soon.Before(earliest) {
			soon = earliest
		}
		if soon.Before(due) {
			due = soon
			timer.Reset(time.Until(due))
		}
	}
}

// wake makes run look at the folder soon.
func (f *follower) wake() {
	select {
	case f.woken <- struct{}{}:
	default:
	}
}

// watch asks for events from a folder. The path is not opened through os.Root, as inotify has
// no way to: if a symlink takes its place, events come from elsewhere, and only cause a look at
// the right folder.
func (f *follower) watch(dir string, watched map[string]bool) {
	if f.watcher == nil {
		return
	}
	if len(watched) >= maxWatched {
		f.l.cannotWatch(errors.New("an account has too many folders"))
		return
	}
	dir = filepath.Join(f.l.root, f.account.Dir, dir)
	switch err := f.watcher.Add(dir); {
	case err == nil:
		watched[dir] = true
	case !errors.Is(err, fs.ErrNotExist):
		f.l.cannotWatch(err)
	}
}

// unwatch drops folders that are gone, and says whether there were any. One that was moved may
// have taken its watch along under its old name, so then the folders must be watched anew.
func (f *follower) unwatch(watched map[string]bool) (gone bool) {
	for dir := range f.watched {
		if !watched[dir] {
			_ = f.watcher.Remove(dir) // fails if the system did it already
			gone = true
		}
	}
	f.watched = watched
	return gone
}

func (l *Library) cannotWatch(err error) {
	l.warned.Do(func() {
		l.log.Warn().AnErr("cause", cause(err)).Dur("rescan", l.pace.rescan).
			Msg("Can't watch every folder, so some changes wait for the next rescan. The limits are fs.inotify.max_user_watches and max_user_instances")
	})
}
