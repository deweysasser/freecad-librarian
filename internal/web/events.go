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

// notices passes on what this package changes itself, as the queue knows only of files.
type notices struct {
	mu      sync.Mutex
	readers map[chan string]<-chan struct{} // with the end of each
}

func (n *notices) subscribe(done <-chan struct{}) chan string {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.readers == nil {
		n.readers = map[chan string]<-chan struct{}{}
	}
	ch := make(chan string)
	n.readers[ch] = done
	return ch
}

func (n *notices) unsubscribe(ch chan string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	delete(n.readers, ch)
}

// note tells every reader that something of an account has changed. It waits for none.
func (n *notices) note(account string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for ch, done := range n.readers {
		go func() {
			select {
			case ch <- account:
			case <-done:
			}
		}()
	}
}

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
	tagged := s.notices.subscribe(ctx.Done())
	defer s.notices.unsubscribe(tagged)
	began := time.Now()
	shown, err := s.shared(ctx, a.viewer())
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
				now, err := s.shared(ctx, a.viewer())
				if err != nil || now != shown && !say(sharedChanged) {
					return // the browser connects again
				}
				shown = now
			}
			mine, others = false, false
			earliest = rest(began)
			continue
		case account = <-changed: // it closes only with ctx
		case account = <-tagged:
		}
		if !mine && !others {
			due.Reset(max(s.pause, time.Until(earliest)))
		}
		if account == me {
			mine = true
		} else if account != "" {
			others = true
		}
	}
}

// still tells whether the person whose stream this is may still come in.
func (s *Server) still(r *http.Request, account string) bool {
	who, ok := s.auth.Identify(r)
	return ok && who.Account.ID == account
}

// shared is a fingerprint of all that a person sees of other people's designs.
func (s *Server) shared(ctx context.Context, v store.Viewer) (sum [32]byte, err error) {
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
