package web

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

const (
	// One person's exports at once. The queue lets three of one owner's wait, so that somebody who
	// exports only their public designs leaves room.
	maxExports = 2
	maxSends   = 2       // of one person to Bambuddy, which can be slow; what is sent does not count as an export
	maxJobs    = 20      // of one person that are remembered
	maxKept    = 2 << 30 // bytes of finished 3MF files; one can have 500 MB
	jobLife    = time.Hour
	maxAsking  = 2 // of one person's requests to Bambuddy at once, not counting what is sent
)

// Export says where exports go.
type Export struct {
	Dir      string           // for finished 3MF files. Nothing else may use it, and New removes all of them
	Bambuddy *bambuddy.Client // nil if there is none
	Keys     *store.Sealer    // for people's Bambuddy keys, or nil
}

// What a job's State may be.
const (
	making  = "making"
	sending = "sending" // to Bambuddy
	done    = "done"
	broken  = "failed"

	removing = "removing" // from Bambuddy what the person ticked. The new file has arrived
)

// job is an export that a person asked for. Only they can see it.
type job struct {
	ID         string    `json:"id"`
	File       string    `json:"file"`
	To         string    `json:"to"`
	Name       string    `json:"name"`
	State      string    `json:"state"`
	Size       int64     `json:"size,omitempty"`
	Result     string    `json:"result,omitempty"` // where to download it
	BambuddyID int       `json:"bambuddy_id,omitempty"`
	Until      time.Time `json:"until,omitzero"` // when it is forgotten
	Error      string    `json:"error,omitempty"`
	Message    string    `json:"message,omitempty"`
	Detail     string    `json:"detail,omitempty"` // for the design's owner only

	Unconfirmed string    `json:"unconfirmed,omitempty"` // why it is not sure that Bambuddy has the file, though it said so
	Removals    []outcome `json:"removals,omitempty"`    // what became of what the person ticked

	account   string // who asked
	mine      bool   // the design is the person's own
	exported  store.File
	sha256    string // of the 3MF
	kept      int64  // bytes on the disk
	forgetter *time.Timer
}

// jobs has everybody's exports, and the files that came of them.
type jobs struct {
	dir  string
	most int64 // bytes to keep
	life time.Duration

	running sync.WaitGroup
	mu      sync.Mutex
	all     []*job // the oldest first
}

func (j *jobs) path(id string) string { return filepath.Join(j.dir, id+".3mf") }

// add remembers a new job, and forgets the person's oldest if they have too many.
func (j *jobs) add(x *job) job {
	j.mu.Lock()
	defer j.mu.Unlock()
	n := 0
	for _, other := range j.all {
		if other.account == x.account {
			n++
		}
	}
	if n >= maxJobs {
		if i := slices.IndexFunc(j.all, func(o *job) bool { return o.account == x.account && o.over() }); i >= 0 {
			j.forget(j.all[i])
		}
	}
	j.all = append(j.all, x)
	return *x
}

func (x *job) over() bool { return x.State == done || x.State == broken }

// forget removes a job with its file. The caller has the lock.
func (j *jobs) forget(x *job) {
	i := slices.Index(j.all, x)
	if i < 0 {
		return
	}
	j.all = slices.Delete(j.all, i, i+1)
	if x.forgetter != nil {
		x.forgetter.Stop()
	}
	j.drop(x)
}

// drop removes the file of a job. The caller has the lock.
func (j *jobs) drop(x *job) {
	if x.kept > 0 {
		_ = os.Remove(j.path(x.ID)) // or the next start does it
		x.kept = 0
	}
}

func (j *jobs) change(x *job, how func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	how()
	if x.over() && x.forgetter == nil {
		x.Until = time.Now().Add(j.life)
		x.forgetter = time.AfterFunc(j.life, func() {
			j.mu.Lock()
			defer j.mu.Unlock()
			j.forget(x)
		})
	}
}

func (j *jobs) find(account, id string) (job, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for _, x := range j.all {
		if x.ID == id && x.account == account {
			return *x, true
		}
	}
	return job{}, false
}

var errNoRoom = errors.New("there is no room for this 3MF now, as others are being sent. Try again later")

// keep saves the 3MF of a job. To make room it forgets finished ones, the oldest of whoever has the most.
func (j *jobs) keep(x *job, data []byte) error {
	j.mu.Lock()
	size, all, of := int64(len(data)), int64(len(data)), map[string]int64{x.account: int64(len(data))}
	fixed := size // what must stay
	for _, other := range j.all {
		all += other.kept
		of[other.account] += other.kept
		if !other.over() {
			fixed += other.kept
		}
	}
	if fixed > j.most { // so nobody loses a result for nothing
		j.mu.Unlock()
		return errNoRoom
	}
	for all > j.most {
		var victim *job
		for _, other := range j.all { // the oldest first
			if other.kept > 0 && other.over() && (victim == nil || of[other.account] > of[victim.account]) {
				victim = other
			}
		}
		all -= victim.kept
		of[victim.account] -= victim.kept
		j.forget(victim)
	}
	x.kept = size
	j.mu.Unlock()

	sum := sha256.Sum256(data)
	err := os.WriteFile(j.path(x.ID), data, 0o600)
	j.mu.Lock()
	defer j.mu.Unlock()
	if err != nil {
		j.drop(x)
		return err
	}
	x.Size, x.sha256 = size, hex.EncodeToString(sum[:])
	return nil
}

// Wait returns when no export is at work any more. New's ctx must have ended, and all requests too.
func (s *Server) Wait() { s.jobs.running.Wait() }

// empty removes what an earlier server has left.
func (j *jobs) empty() error {
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return err
	}
	files, err := os.ReadDir(j.dir)
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".3mf") {
			err = errors.Join(err, os.Remove(filepath.Join(j.dir, f.Name())))
		}
	}
	return err
}

// bodiesID names a list of bodies in a version with exactly this content. What people send back tells
// whether they chose from the list as it is now. It depends on a secret, as others must not find out
// by trying what the parts in the list are called.
func (s *Server) bodiesID(f store.File, bodies []convert.Body) string {
	list, _ := json.Marshal(bodies) // strings and bools can't fail
	h := hmac.New(sha256.New, s.secret)
	_, _ = h.Write([]byte(f.SHA256))
	_, _ = h.Write(list)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

var errBadBodies = errors.New("choose at least one body, and each from the list and only once")

// ticked says whether a body is exported unless the person chooses others. One that was made as a body is
// meant to be printed, even if it was hidden to see another.
func ticked(b convert.Body) bool { return b.Kind == "body" || b.Visible }

// exportable lists the bodies of a version to choose from.
func (s *Server) exportable(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	bodies, err := s.bodiesOf(*a.file)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type body struct {
		convert.Body
		Ticked bool `json:"ticked"`
	}
	shown := bodies
	if !a.mine {
		shown = bodiesForOthers(bodies)
	}
	list := make([]body, len(shown))
	for i, b := range shown {
		list[i] = body{b, ticked(b)}
	}
	reply(w, http.StatusOK, map[string]any{"bodies": list, "bodies_id": s.bodiesID(*a.file, bodies)})
}

func (s *Server) bodiesOf(f store.File) ([]convert.Body, error) {
	state := s.queue.State(f)
	if state.Status != work.Ready && state.Status != work.Empty {
		return nil, work.ErrNotReady
	}
	return state.Bodies, nil
}

// choose finds the bodies that a person has named, or with nil those that are ticked at first. Others
// than the owner name links as bodiesForOthers does, and get a 3MF that doesn't name the parts either.
func choose(bodies []convert.Body, names *[]string, mine bool) ([]convert.Chosen, error) {
	shown := bodies
	if !mine {
		shown = bodiesForOthers(bodies)
	}
	var chosen []convert.Chosen
	for i, b := range shown {
		if names == nil && ticked(b) || names != nil && slices.Contains(*names, b.Name) {
			c := convert.Chosen{Name: bodies[i].Name}
			if !mine && b.Kind == "link" {
				c.Label = fmt.Sprintf("Part %d", i+1)
			}
			chosen = append(chosen, c)
		}
	}
	if len(chosen) == 0 || names != nil && len(chosen) != len(*names) {
		return nil, errBadBodies
	}
	return chosen, nil
}

// decode reads a body that is one JSON object with nothing unknown in it.
func decode(r *http.Request, v any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(v)
	if err == nil {
		if _, err = d.Token(); errors.Is(err, io.EOF) {
			return nil
		}
	}
	var large *http.MaxBytesError
	if errors.As(err, &large) || errors.Is(err, errIncomplete) {
		return err
	}
	return store.ErrBadQuery
}

// export starts to make a 3MF.
func (s *Server) export(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	var in struct {
		Bodies   *[]string `json:"bodies"`
		BodiesID string    `json:"bodies_id"`
		To       string    `json:"to"`
		Folder   *int      `json:"folder"`
		Remove   []removal `json:"remove"`
	}
	err := decode(r, &in)
	in.To = cmp.Or(in.To, "download")
	push := in.To == "bambuddy"
	if err == nil && (!push && in.To != "download" || !push && in.Folder != nil || in.Bodies != nil && in.BodiesID == "" || !removable(in.Remove, push)) {
		err = store.ErrBadQuery
	}
	if err == nil && push {
		_, err = s.bambuddyKey(r.Context(), a.who.Account.ID)
	}
	var bodies []convert.Body
	if err == nil {
		bodies, err = s.bodiesOf(*a.file)
	}
	var chosen []convert.Chosen
	switch {
	case err != nil:
	case in.Bodies != nil && in.BodiesID != s.bodiesID(*a.file, bodies):
		err = work.ErrChanged
	default:
		chosen, err = choose(bodies, in.Bodies, a.mine)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	account := a.who.Account.ID
	if push && !s.sends.take(account) {
		w.Header().Set("Retry-After", "10")
		refuse(w, http.StatusTooManyRequests, "too_many", "You are sending several files to Bambuddy already. Try again when one is done.")
		return
	}
	if !s.exporting.take(account) {
		if push {
			s.sends.free(account)
		}
		w.Header().Set("Retry-After", "10")
		refuse(w, http.StatusTooManyRequests, "too_many", "You are exporting several designs already. Try again when one is done.")
		return
	}
	name := path.Base(a.file.Path)
	x := &job{ID: rand.Text(), File: a.file.ID, To: in.To, Name: strings.TrimSuffix(name, path.Ext(name)) + ".3mf", State: making,
		account: account, mine: a.mine, exported: *a.file}
	now := s.jobs.add(x)
	file := *a.file
	s.jobs.running.Go(func() {
		if push {
			defer s.sends.free(account)
		}
		s.run(x, file, chosen, in.Folder, in.Remove, func() { s.exporting.free(account) })
	})
	reply(w, http.StatusAccepted, now)
}

// run does a job. It calls made when the 3MF is made, or can't be.
func (s *Server) run(x *job, file store.File, chosen []convert.Chosen, folder *int, remove []removal, made func()) {
	id := 0
	unconfirmed, removals := "", []outcome(nil)
	data, err := s.queue.Export(s.life, x.account, file, chosen)
	if err == nil {
		err = s.jobs.keep(x, data)
		data = nil // while it is sent, the disk has it
	}
	made()
	if err == nil && x.To == "bambuddy" {
		s.jobs.change(x, func() { x.State = sending })
		var key string
		if key, id, err = s.push(x, folder); err == nil {
			unconfirmed, removals = s.afterwards(x, key, id, folder, remove)
		}
	}
	code, message, detail := "", "", ""
	if err != nil {
		code, message, detail = s.explain(x, err)
	}
	s.jobs.change(x, func() {
		if err != nil || x.To == "bambuddy" {
			s.jobs.drop(x)
		}
		if err != nil {
			x.State, x.Error, x.Message = broken, code, message
			if x.mine {
				x.Detail = detail
			}
			return
		}
		x.State, x.BambuddyID, x.Unconfirmed, x.Removals = done, id, unconfirmed, removals
		if x.To == "download" {
			x.Result = "/api/v1/jobs/" + x.ID + "/file"
		}
	})
}

// push sends a finished 3MF to Bambuddy, if the person may still have it. It gives the key that it used, and the file's ID.
func (s *Server) push(x *job, folder *int) (string, int, error) {
	f, err := os.Open(s.jobs.path(x.ID))
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	account, err := s.st.Account(s.life, x.account)
	if err != nil {
		return "", 0, err
	}
	if account.Disabled {
		return "", 0, store.ErrNotFound
	}
	key, err := s.bambuddyKey(s.life, x.account)
	if err != nil {
		return "", 0, err
	}
	if err := s.stillShown(s.life, *x); err != nil {
		return "", 0, err
	}
	id, err := s.bambuddy.Upload(s.life, key, folder, x.Name, f, x.Size)
	return key, id, err
}

// explain says for the person why a job failed, and in the log what its operator should know.
func (s *Server) explain(x *job, err error) (code, message, detail string) {
	var export *work.ExportError
	if errors.As(err, &export) {
		return "export_failed", export.Reason, export.Detail
	}
	if errors.Is(err, bambuddy.ErrFailed) {
		s.log.Warn().Err(err).Str("account", x.account).Msg("A 3MF was not sent")
	}
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			return known.code, err.Error(), ""
		}
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "not_found", notFound, ""
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		s.log.Error().Msg("The disk is full")
		return "disk_full", diskFull, ""
	}
	if s.life.Err() == nil {
		s.log.Error().Err(pathless(err)).Str("account", x.account).Msg("An export failed")
	}
	return "internal", wentWrong, ""
}

// stillShown is ErrNotFound if a design of somebody else is no longer shared, or not what it was.
func (s *Server) stillShown(ctx context.Context, x job) error {
	if x.mine {
		return nil
	}
	f, err := s.st.File(ctx, store.Viewer{Account: x.account}, x.File)
	if err == nil && !f.Same(x.exported) {
		err = store.ErrNotFound
	}
	return err
}

// jobOf finds the job that a request is about.
func (s *Server) jobOf(r *http.Request) (job, error) {
	x, ok := s.jobs.find(askOf(r).who.Account.ID, r.PathValue("id"))
	if !ok {
		return job{}, store.ErrNotFound
	}
	return x, s.stillShown(r.Context(), x)
}

func (s *Server) job(w http.ResponseWriter, r *http.Request) {
	x, err := s.jobOf(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, x)
}

func (s *Server) downloadJob(w http.ResponseWriter, r *http.Request) {
	x, err := s.jobOf(r)
	if err == nil && x.Result == "" {
		err = store.ErrNotFound
	}
	var f *os.File
	if err == nil {
		if f, err = os.Open(s.jobs.path(x.ID)); errors.Is(err, os.ErrNotExist) { // it was forgotten just now
			err = store.ErrNotFound
		}
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer f.Close()
	attach(w, r, f, x.Name, x.sha256)
}

// ---- Bambuddy ----

var (
	errNoBambuddy = errors.New("sending to Bambuddy is off here, as whoever runs this server has not set --bambuddy-url")
	errNoSealer   = errors.New("sending to Bambuddy is off here, as whoever runs this server has not set LIBRARIAN_KEY, which protects people's Bambuddy keys")
	errNoKey      = errors.New("save your Bambuddy API key first")
	errBadKey     = bambuddy.CheckKey("")
)

// bambuddyOff says why nobody can send to Bambuddy, or nil.
func (s *Server) bambuddyOff() error {
	switch {
	case s.bambuddy == nil:
		return errNoBambuddy
	case s.keys == nil:
		return errNoSealer
	}
	return nil
}

// bambuddyKey is a person's API key.
func (s *Server) bambuddyKey(ctx context.Context, account string) (string, error) {
	if err := s.bambuddyOff(); err != nil {
		return "", err
	}
	key, err := s.st.BambuddyKey(ctx, s.keys, account)
	if errors.Is(err, store.ErrSealed) {
		s.log.Warn().Err(err).Str("account", account).Msg("A Bambuddy key counts as not saved")
		err = store.ErrNotFound
	}
	if errors.Is(err, store.ErrNotFound) {
		err = errNoKey
	}
	return key, err
}

// aboutBambuddy says whether a person can send to Bambuddy. Of their key it tells only that there is one,
// and of their default folder what was saved: it may be gone from Bambuddy.
func (s *Server) aboutBambuddy(w http.ResponseWriter, r *http.Request) {
	problem := ""
	_, err := s.bambuddyKey(r.Context(), askOf(r).who.Account.ID)
	if off := s.bambuddyOff(); off != nil {
		problem = off.Error()
	} else if err != nil && !errors.Is(err, errNoKey) {
		s.fail(w, r, err)
		return
	}
	folder, failure := s.st.BambuddyFolder(r.Context(), askOf(r).who.Account.ID)
	if failure != nil {
		s.fail(w, r, failure)
		return
	}
	older, failure := s.st.RemoveOlder(r.Context(), askOf(r).who.Account.ID)
	if failure != nil {
		s.fail(w, r, failure)
		return
	}
	reply(w, http.StatusOK, map[string]any{"on": problem == "", "problem": problem, "key": err == nil, "folder": folder, "remove_older": older})
}

func (s *Server) bambuddyFolders(w http.ResponseWriter, r *http.Request) {
	account := askOf(r).who.Account.ID
	if !s.asking.take(account) {
		w.Header().Set("Retry-After", "10")
		refuse(w, http.StatusTooManyRequests, "too_many", "Bambuddy is being asked for its folders already. Try again soon.")
		return
	}
	defer s.asking.free(account)
	key, err := s.bambuddyKey(r.Context(), account)
	var have []bambuddy.Folder
	if err == nil {
		have, err = s.bambuddy.Folders(r.Context(), key)
	}
	if err != nil {
		if errors.Is(err, bambuddy.ErrFailed) && r.Context().Err() == nil {
			s.log.Warn().Err(err).Msg("Bambuddy did not list its folders")
		}
		s.fail(w, r, err)
		return
	}
	type folder struct {
		ID   int    `json:"id"`
		Path string `json:"path"`
	}
	list := make([]folder, len(have))
	for i, f := range have {
		list[i] = folder(f)
	}
	reply(w, http.StatusOK, map[string]any{"folders": list})
}

func (s *Server) saveBambuddyKey(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Key string `json:"key"`
	}
	err := decode(r, &in)
	if err == nil {
		err = s.bambuddyOff()
	}
	if err == nil {
		in.Key = strings.TrimSpace(in.Key)
		if bambuddy.CheckKey(in.Key) != nil {
			err = errBadKey
		}
	}
	if err == nil {
		err = s.st.SetBambuddyKey(r.Context(), s.keys, askOf(r).who.Account.ID, in.Key)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteBambuddyKey(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteBambuddyKey(r.Context(), askOf(r).who.Account.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxFolderPath is more than a folder's path in Bambuddy should ever have, in bytes.
const maxFolderPath = 10_000

// saveBambuddyFolder saves the folder that the page chooses at first. It does not ask Bambuddy for it, as
// the page has just done so, and does again before each use.
func (s *Server) saveBambuddyFolder(w http.ResponseWriter, r *http.Request) {
	var in store.Folder
	err := decode(r, &in)
	if err == nil && (in.ID < 1 || in.Path == "" || len(in.Path) > maxFolderPath) {
		err = store.ErrBadQuery
	}
	if err == nil {
		err = s.bambuddyOff()
	}
	if err == nil {
		err = s.st.SetBambuddyFolder(r.Context(), askOf(r).who.Account.ID, in)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteBambuddyFolder(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteBambuddyFolder(r.Context(), askOf(r).who.Account.ID); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
