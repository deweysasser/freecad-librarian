package web

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/work"
)

// Metrics gives numbers about the whole library, for Prometheus. It asks nobody who they are, so
// serve it only where the operator looks.
func (s *Server) Metrics() http.Handler {
	var mu sync.Mutex
	var text string
	var made time.Time
	mux := http.NewServeMux()
	current := func(ctx context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		if time.Since(made) > 15*time.Second { // it reads a small file for each version
			fresh, err := s.metrics(ctx)
			if err != nil {
				return "", err
			}
			text, made = fresh, time.Now()
		}
		return text, nil
	}
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		now, err := current(r.Context())
		if err != nil {
			s.log.Err(err).Msg("Can't make the metrics")
			http.Error(w, "the metrics can't be made", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(now))
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Who does not read the answer has only so long.
		mux.ServeHTTP(&response{ResponseWriter: w, control: http.NewResponseController(w), patience: s.patience}, r)
	})
}

func (s *Server) metrics(ctx context.Context) (string, error) {
	// Versions asks nobody's permission: only numbers may come of it.
	versions, err := s.st.Versions(ctx)
	if err != nil {
		return "", err
	}
	designs, states := 0, map[string]int{}
	for _, f := range versions {
		if f.Current {
			designs++
		}
		states[s.queue.State(f).Status]++
	}
	stopped := 0
	if s.queue.Problem() != "" {
		stopped = 1
	}
	var b strings.Builder
	typed := func(kind, name, help string) {
		fmt.Fprintf(&b, "# HELP librarian_%s %s\n# TYPE librarian_%s %s\n", name, help, name, kind)
	}
	metric := func(name, help string) { typed("gauge", name, help) }
	metric("designs", "Designs of all accounts that are not disabled.")
	fmt.Fprintf(&b, "librarian_designs %d\n", designs)
	metric("versions", "Their versions by the state of the conversion.")
	for _, state := range []string{work.Waiting, work.Running, work.Ready, work.Empty, work.Failed} {
		fmt.Fprintf(&b, "librarian_versions{conversion=%q} %d\n", state, states[state])
	}
	metric("queue_length", "Versions whose conversion is waiting or running.")
	fmt.Fprintf(&b, "librarian_queue_length %d\n", states[work.Waiting]+states[work.Running])
	failures := s.queue.Failures()
	typed("counter", "conversion_failures_total", "Since the start: designs that could not be converted, and connections to the converter that failed.")
	fmt.Fprintf(&b, "librarian_conversion_failures_total{cause=\"design\"} %d\n", failures.Designs)
	fmt.Fprintf(&b, "librarian_conversion_failures_total{cause=\"converter\"} %d\n", failures.Connections)
	metric("conversion_stopped", "1 while nothing is converted, as results can't be saved.")
	fmt.Fprintf(&b, "librarian_conversion_stopped %d\n", stopped)
	metric("last_scan_timestamp_seconds", "When the last complete scan of an account's folder was, or 0 for none since the start.")
	scans := s.lib.Scanned()
	all, err := s.st.Accounts(ctx)
	if err != nil {
		return "", err
	}
	for _, a := range all {
		if a.Disabled { // nobody waits for its folder, which may be gone on purpose
			delete(scans, a.ID)
		}
	}
	accounts := slices.Sorted(maps.Keys(scans))
	for _, id := range accounts {
		at := int64(0)
		if !scans[id].IsZero() {
			at = scans[id].Unix()
		}
		fmt.Fprintf(&b, "librarian_last_scan_timestamp_seconds{account=%q} %d\n", id, at)
	}
	metric("library_problem", "1 while an account's list of designs is not up to date, or lacks files. The reason is one of missing, empty, many, index, unread and large.")
	for _, id := range accounts {
		problem, reason := 0, s.lib.Kind(id)
		if reason != "" {
			problem = 1
		}
		fmt.Fprintf(&b, "librarian_library_problem{account=%q,reason=%q} %d\n", id, reason, problem)
	}
	return b.String(), nil
}
