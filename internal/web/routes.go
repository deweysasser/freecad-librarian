// Package web is the HTTP API and the page. Every handler is in routes, with who may use it.
package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/sys/unix"

	"github.com/deweysasser/freecad-librarian/docs"
	"github.com/deweysasser/freecad-librarian/internal/auth"
	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

// Need is who may use a route. For all but Anyone the person must have signed in, and a token that
// may only read can't change anything.
type Need int

// For a route with {id}, "the thing" is the design or file with that ID.
const (
	Anyone      Need = iota
	SignedIn         // and the handler deals only with what is the person's own, or asks the store what they see
	Reader           // who may see the thing: its owner, and everybody else if it is public
	Owner            // the owner of the thing
	OwnerWrite       // the same, or for their own folder, but not with a token that may only read
	BrowserOnly      // not with any token
)

// Route is a pattern of http.ServeMux with its handler, which can find out more with askOf.
type Route struct {
	Pattern string
	Need    Need
	Handle  http.HandlerFunc
}

const uploadRoute = "PUT /api/v1/files"

// routes has every handler but the one for unknown addresses, which only says that there is nothing.
// The tests check who may use each, so add none in another way.
func (s *Server) routes() []Route {
	return []Route{
		{"GET /{$}", Anyone, s.page},
		{"GET /static/{name}", Anyone, s.static},
		{"GET /healthz", Anyone, s.health},
		{"GET /login", Anyone, s.auth.Login},
		{"GET " + auth.CallbackPath, Anyone, s.auth.Callback},
		{"POST /logout", Anyone, s.auth.Logout},
		{"GET /llms.txt", Anyone, text(docs.LLMs)},
		{"GET /api/v1/openapi.yaml", Anyone, s.openapi},
		{"GET /api/v1/guide.md", Anyone, text(docs.API)},

		{"GET /api/v1/me", SignedIn, s.me},
		{"GET /api/v1/designs", SignedIn, s.designs},
		{"GET /api/v1/tags", SignedIn, s.tags},
		{"GET /api/v1/tags/export", SignedIn, s.exportTags},
		{"GET /api/v1/folders", SignedIn, s.folders},
		{"GET /api/v1/events", SignedIn, s.events},

		{"GET /api/v1/designs/{id}", Reader, s.design},
		{"GET /api/v1/designs/{id}/sharing", Owner, s.sharing},
		{"PUT /api/v1/designs/{id}/tags/{tag...}", OwnerWrite, s.addTag},
		{"DELETE /api/v1/designs/{id}/tags/{tag...}", OwnerWrite, s.removeTag},
		{"POST /api/v1/designs/{id}/move", OwnerWrite, s.moveDesign},
		{"DELETE /api/v1/designs/{id}", OwnerWrite, s.deleteDesign},
		{"POST /api/v1/designs/{id}/restore", OwnerWrite, s.restoreDesign},

		{uploadRoute, OwnerWrite, s.upload},
		{"GET /api/v1/files/{id}", Reader, s.limited(s.download)},
		{"GET /api/v1/files/{id}/mesh", Reader, s.mesh},
		{"GET /api/v1/files/{id}/thumbnail", Reader, s.thumbnail},
		{"POST /api/v1/files/{id}/retry", OwnerWrite, s.retry},
		{"POST /api/v1/files/{id}/move", OwnerWrite, s.moveFile},
		{"DELETE /api/v1/files/{id}", OwnerWrite, s.deleteFile},
		{"POST /api/v1/files/{id}/restore", OwnerWrite, s.restoreFile},
		{"GET /api/v1/files/{id}/3mf", Reader, s.exportable},
		{"POST /api/v1/files/{id}/3mf", Reader, s.export},
		{"GET /api/v1/files/{id}/sent", Reader, s.listSent},

		{"GET /api/v1/jobs/{id}", SignedIn, s.job},
		{"GET /api/v1/jobs/{id}/file", SignedIn, s.limited(s.downloadJob)},
		{"GET /api/v1/bambuddy", SignedIn, s.aboutBambuddy},
		{"GET /api/v1/bambuddy/folders", SignedIn, s.bambuddyFolders},
		{"PUT /api/v1/bambuddy/key", BrowserOnly, s.saveBambuddyKey},
		{"DELETE /api/v1/bambuddy/key", BrowserOnly, s.deleteBambuddyKey},
		{"PUT /api/v1/bambuddy/folder", BrowserOnly, s.saveBambuddyFolder},
		{"DELETE /api/v1/bambuddy/folder", BrowserOnly, s.deleteBambuddyFolder},
		{"PUT /api/v1/bambuddy/remove-older", BrowserOnly, s.removeOlder(true)},
		{"DELETE /api/v1/bambuddy/remove-older", BrowserOnly, s.removeOlder(false)},

		{"GET /api/v1/replaced", SignedIn, s.replaced},
		{"GET /api/v1/replaced/{id}", SignedIn, s.limited(s.downloadReplaced)},

		{"GET /api/v1/tokens", BrowserOnly, s.tokens},
		{"POST /api/v1/tokens", BrowserOnly, s.newToken},
		{"DELETE /api/v1/tokens/{id}", BrowserOnly, s.deleteToken},
	}
}

const (
	maxBody      = 64 << 10 // of a request, except for an upload
	maxUploads   = 3        // of one person at once
	maxDownloads = 5        // of one person at once, not counting pictures and meshes
	maxStreams   = 20       // of events; each browser tab has one
)

// Server answers requests.
type Server struct {
	auth     *auth.Auth
	st       *store.Store
	lib      *library.Library
	queue    *work.Queue
	log      zerolog.Logger
	stopping <-chan struct{}

	uploads, downloads, streams, exporting, sends, asking slots
	looks                                                 sync.Map // by account ID, a *look

	life     context.Context // of the server, for what goes on after a request
	jobs     *jobs
	secret   []byte // for bodiesID
	bambuddy *bambuddy.Client
	keys     *store.Sealer

	patience time.Duration // how long a connection may stand still while something is to be sent
	recheck  time.Duration // how often it is asked whether a stream's person may still come in
	pause    time.Duration // the least between two events
}

// New prepares a server. Its event streams and exports end with ctx, which a graceful shutdown needs.
func New(ctx context.Context, a *auth.Auth, st *store.Store, lib *library.Library, queue *work.Queue, to Export, log zerolog.Logger) (*Server, error) {
	kept := &jobs{dir: to.Dir, most: maxKept, life: jobLife}
	if err := kept.empty(); err != nil {
		return nil, fmt.Errorf("the folder for exports: %w", err)
	}
	secret := make([]byte, 32)
	_, _ = rand.Read(secret) // it never fails
	return &Server{auth: a, st: st, lib: lib, queue: queue, log: log, stopping: ctx.Done(),
		uploads: slots{most: maxUploads}, downloads: slots{most: maxDownloads}, streams: slots{most: maxStreams},
		exporting: slots{most: maxExports}, sends: slots{most: maxSends}, asking: slots{most: maxAsking},
		life: ctx, jobs: kept, secret: secret, bambuddy: to.Bambuddy, keys: to.Keys,
		patience: 30 * time.Second, recheck: 30 * time.Second, pause: time.Second}, nil
}

// Handler serves the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, route := range s.routes() {
		mux.HandleFunc(route.Pattern, s.guard(route))
	}
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { s.fail(w, r, store.ErrNotFound) })
	origin := http.NewCrossOriginProtection()
	origin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refuse(w, http.StatusForbidden, "other_site", "This request came from another site.")
	}))
	protected := origin.Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Cache-Control", "no-store")
		out := &response{ResponseWriter: w, control: http.NewResponseController(w), patience: s.patience}
		in := &request{ReadCloser: r.Body, control: out.control, patience: s.patience}
		out.extend()
		if r.Body == http.NoBody {
			in.done()
		} else {
			in.extend()
		}
		r.Body = in
		protected.ServeHTTP(out, r)

		// Without the address, which has names and what people search for.
		level := zerolog.DebugLevel
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			level = zerolog.InfoLevel
		}
		s.log.WithLevel(level).Str("route", r.Pattern).Int("status", out.status).Str("account", out.account).
			Dur("took", time.Since(start)).Msg("Request")
	})
}

// ask is what guard has found out about a request.
type ask struct {
	who     auth.Who
	mine    bool          // the design or file is the person's own
	design  *store.Design // for a route with a design's {id}, as the person may see it
	file    *store.File   // the same for a file
	deleted bool          // the request has deleted=1
}

type askKey struct{}

func askOf(r *http.Request) ask { return r.Context().Value(askKey{}).(ask) }

// viewer is who asks for a list, with what they have deleted if they ask for that too.
func (a ask) viewer() store.Viewer {
	return store.Viewer{Account: a.who.Account.ID, Deleted: a.deleted}
}

// guard lets only those through whom the route is for.
func (s *Server) guard(route Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if route.Pattern != uploadRoute {
			r.Body = http.MaxBytesReader(w, r.Body, maxBody)
		}
		if route.Need == Anyone {
			route.Handle(w, r)
			return
		}
		who, ok := s.auth.Identify(r)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			refuse(w, http.StatusUnauthorized, "signed_out", "Sign in again, or check the token.")
			return
		}
		if out, ok := w.(*response); ok {
			out.account = who.Account.ID
		}
		changes := route.Need == OwnerWrite || r.Method != http.MethodGet && r.Method != http.MethodHead
		switch {
		case route.Need == BrowserOnly && who.Token:
			refuse(w, http.StatusForbidden, "browser_only", "This can be done in the browser only, and not with a token.")
			return
		case changes && !who.Write:
			refuse(w, http.StatusForbidden, "read_only_token", "This token may only read.")
			return
		}

		a := ask{who: who, mine: true, deleted: r.URL.Query().Get("deleted") == "1"}
		byID := store.Viewer{Account: who.Account.ID, Deleted: true} // what has an ID is found, deleted or not
		var err error
		switch id := r.PathValue("id"); {
		case strings.Contains(route.Pattern, "/designs/{id}"):
			var d store.Design
			d, err = s.st.Design(r.Context(), byID, id)
			a.design, a.mine = &d, d.Mine
		case strings.Contains(route.Pattern, "/files/{id}"):
			var f store.File
			f, err = s.st.File(r.Context(), byID, id)
			a.file, a.mine = &f, f.Account == who.Account.ID
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		if !a.mine && route.Need != Reader {
			refuse(w, http.StatusForbidden, "not_yours", "Only its owner can do that.")
			return
		}
		inner := r.WithContext(context.WithValue(r.Context(), askKey{}, a))
		route.Handle(w, inner)
	}
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) // the client may be gone
}

// refuse answers with an error. message is for a person, and code for a program.
func refuse(w http.ResponseWriter, status int, code, message string) {
	reply(w, status, map[string]string{"error": code, "message": message})
}

// refusals are the errors that are the asker's. Their own texts are fit for people.
var refusals = []struct {
	err    error
	status int
	code   string
}{
	{store.ErrBadTag, http.StatusBadRequest, "bad_tag"},
	{store.ErrTooManyTags, http.StatusBadRequest, "too_many_tags"},
	{auth.ErrInvalid, http.StatusBadRequest, "bad_token"},
	{library.ErrExists, http.StatusConflict, "exists"},
	{library.ErrChanged, http.StatusPreconditionFailed, "changed"},
	{library.ErrReadOnly, http.StatusForbidden, "read_only"},
	{library.ErrBadPath, http.StatusBadRequest, "bad_path"},
	{library.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
	{work.ErrNotReady, http.StatusConflict, "not_ready"},
	{errIncomplete, http.StatusBadRequest, "incomplete"},
	{work.ErrChanged, http.StatusConflict, "changed"},
	{work.ErrBusy, http.StatusTooManyRequests, "too_many"},
	{work.ErrUnavailable, http.StatusServiceUnavailable, "no_converter"},
	{errBadBodies, http.StatusBadRequest, "bad_bodies"},
	{errNoRoom, http.StatusTooManyRequests, "too_many"},
	{errNoBambuddy, http.StatusConflict, "bambuddy_off"},
	{errNoSealer, http.StatusConflict, "bambuddy_off"},
	{errNoKey, http.StatusConflict, "no_bambuddy_key"},
	{errBadKey, http.StatusBadRequest, "bad_key"},
	// Not 401 or 403, which would be about this server.
	{bambuddy.ErrKey, http.StatusConflict, "bambuddy_key"},
	{bambuddy.ErrRights, http.StatusConflict, "bambuddy_rights"},
	{bambuddy.ErrRead, http.StatusConflict, "bambuddy_rights"},
	{bambuddy.ErrFolder, http.StatusConflict, "bambuddy_folder"},
	{bambuddy.ErrFailed, http.StatusBadGateway, "bambuddy_failed"},
}

// What people are told in more than one place.
const (
	notFound  = "There is no such thing here, or it is not shared with you."
	diskFull  = "The server's disk is full."
	wentWrong = "Something went wrong here. Try again."
)

// errIncomplete means that a request's body did not arrive.
var errIncomplete = errors.New("the request broke off")

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			refuse(w, known.status, known.code, err.Error())
			return
		}
	}
	var large *http.MaxBytesError
	switch {
	case errors.Is(err, store.ErrNotFound):
		refuse(w, http.StatusNotFound, "not_found", notFound)
	case errors.Is(err, store.ErrBadQuery):
		refuse(w, http.StatusBadRequest, "bad_query", "The request has a value that can't be used.")
	case errors.As(err, &large):
		refuse(w, http.StatusRequestEntityTooLarge, "too_large", "The request is too large.")
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		s.log.Error().Msg("The disk is full")
		refuse(w, http.StatusInsufficientStorage, "disk_full", diskFull)
	default:
		if r.Context().Err() == nil {
			s.log.Error().Err(pathless(err)).Str("route", r.Pattern).Msg("A request failed")
		}
		refuse(w, http.StatusInternalServerError, "internal", wentWrong)
	}
}

// pathless is an error without the path it is about, which does not belong in the log.
func pathless(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}

// response gives a client only so long to take each piece, and notes what there is to log.
type response struct {
	http.ResponseWriter
	control  *http.ResponseController
	patience time.Duration
	status   int
	account  string
}

func (w *response) extend() { _ = w.control.SetWriteDeadline(time.Now().Add(w.patience)) }

func (w *response) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.extend()
	w.ResponseWriter.WriteHeader(status)
}

func (w *response) Write(p []byte) (n int, err error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	for piece := range slices.Chunk(p, 32<<10) {
		w.extend()
		m, err := w.ResponseWriter.Write(piece)
		if n += m; err != nil {
			return n, err
		}
	}
	return n, nil
}

// Unwrap is for http.ResponseController.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// request gives a client only so long to send each piece of the body.
type request struct {
	io.ReadCloser
	control  *http.ResponseController
	patience time.Duration
}

func (b *request) extend() { _ = b.control.SetReadDeadline(time.Now().Add(b.patience)) }

// done ends the deadline, as after the body the connection is read only to see it close, and a
// deadline that passes then would cancel the request.
func (b *request) done() { _ = b.control.SetReadDeadline(time.Time{}) }

func (b *request) Read(p []byte) (int, error) {
	b.extend()
	n, err := b.ReadCloser.Read(p)
	switch {
	case errors.Is(err, io.EOF):
		b.done()
	case err != nil:
		err = errIncomplete
	}
	return n, err
}

// slots limits how many of something each person has at once.
type slots struct {
	most int
	mu   sync.Mutex
	used map[string]int
}

func (s *slots) take(account string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[account] >= s.most {
		return false
	}
	if s.used == nil {
		s.used = map[string]int{}
	}
	s.used[account]++
	return true
}

func (s *slots) free(account string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used[account]--; s.used[account] == 0 {
		delete(s.used, account)
	}
}
