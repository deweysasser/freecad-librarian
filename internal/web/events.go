package web

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

const (
	mineChanged   = "event: changed\ndata: {\"scope\":\"mine\"}\n\n"
	sharedChanged = "event: changed\ndata: {\"scope\":\"shared\"}\n\n"
)

// events tells a browser when to ask again. For the person's own designs that is whenever something
// happens to them. For those of others it is only when what this person sees of them is different: a
// mere "something happened" would tell of what they keep private.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	me := a.who.Account.ID
	if !s.streams.take(me) {
		w.Header().Set("Retry-After", "60")
		refuse(w, http.StatusTooManyRequests, "too_many", "You have too many pages open.")
		return
	}
	defer s.streams.free(me)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	changed := s.queue.Watch(ctx)
	began := time.Now()
	shown, err := s.shared(ctx, a.viewer(), began) // none older, or what ends right after it was shared would look like no change
	if err != nil {
		s.fail(w, r, err)
		return
	}

	control := http.NewResponseController(w)
	say := func(text string) bool {
		_, err := w.Write([]byte(text))
		return err == nil && control.Flush() == nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no") // for proxies
	if !say(": what you see is watched from here on\n\n") {
		return
	}

	// To find out what somebody sees may take a while, and must not become all this does.
	rest := func(since time.Time) time.Time { return time.Now().Add(max(s.pause, 10*time.Since(since))) }
	earliest := rest(began)
	recheck := time.NewTicker(s.recheck)
	defer recheck.Stop()
	due := time.NewTimer(time.Hour)
	due.Stop()
	defer due.Stop()
	mine, others := false, false
	var told time.Time // of the last change of others
	for {
		var account string
		select {
		case <-ctx.Done():
			return
		case <-s.stopping:
			return
		case <-recheck.C:
			if !s.still(r, me) || !say(": still here\n\n") {
				return
			}
			continue
		case <-due.C:
			began := time.Now()
			if !s.still(r, me) || mine && !say(mineChanged) {
				return
			}
			if others {
				now, err := s.shared(ctx, a.viewer(), told)
				if err != nil || now != shown && !say(sharedChanged) {
					return // the browser connects again
				}
				shown = now
			}
			mine, others = false, false
			earliest = rest(began)
			continue
		case account = <-changed: // it closes only with ctx
		}
		if !mine && !others {
			due.Reset(max(s.pause, time.Until(earliest)))
		}
		if account == me {
			mine = true
		} else if account != "" {
			others, told = true, time.Now()
		}
	}
}

// still tells whether the person whose stream this is may still come in.
func (s *Server) still(r *http.Request, account string) bool {
	who, ok := s.auth.Identify(r)
	return ok && who.Account.ID == account
}

// look is a fingerprint of all that a person sees of other people's designs.
type look struct {
	mu    sync.Mutex // held while somebody makes it
	began time.Time
	sum   [32]byte
}

// shared gives a look that began after since. The streams of one person use the same.
func (s *Server) shared(ctx context.Context, v store.Viewer, since time.Time) ([32]byte, error) {
	known, _ := s.looks.LoadOrStore(v.Account, &look{})
	l := known.(*look)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.began.After(since) {
		return l.sum, nil
	}
	began := time.Now()
	sum, err := s.lookAtShared(ctx, v)
	if err == nil {
		l.began, l.sum = began, sum
	}
	return sum, err
}

func (s *Server) lookAtShared(ctx context.Context, v store.Viewer) (sum [32]byte, err error) {
	hash := sha256.New()
	out := json.NewEncoder(hash)
	for q := (store.Query{Scope: store.ScopeShared, Sort: store.SortName, Limit: mostListed}); ; {
		page, err := s.st.Search(ctx, v, q)
		if err != nil {
			return sum, err
		}
		for _, c := range page.Designs {
			d, err := s.st.Design(ctx, v, c.ID)
			if errors.Is(err, store.ErrNotFound) {
				continue
			}
			if err != nil {
				return sum, err
			}
			if err := out.Encode(s.fullDesign(d)); err != nil {
				return sum, err
			}
		}
		if q.Cursor = page.Next; q.Cursor == "" {
			return [32]byte(hash.Sum(nil)), nil
		}
	}
}
