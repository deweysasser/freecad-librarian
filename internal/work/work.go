// Package work sends designs to the converter, the most wanted first, and keeps what it makes of them.
package work

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// What a State's Status may be.
const (
	Waiting = "waiting" // also when the queue has not seen the file yet
	Running = "running"
	Ready   = "ready"
	Empty   = "empty" // there is nothing to show, such as in a design of sketches only
	Failed  = "failed"
)

// State is how far the conversion of a file is.
type State struct {
	Status string
	Reason string // one of a few fixed sentences, or "": fit for anyone who may see the file
	// Detail is for the file's owner only, never for others who may see the file. It can have text
	// that a design made up, and the names of other files.
	Detail string
	Bodies []convert.Body // only when ready or empty
}

// ExportError says why the converter made no 3MF. As in State, Detail is for the owner only.
type ExportError struct{ Reason, Detail string }

// Error leaves out Detail.
func (e *ExportError) Error() string { return e.Reason }

var (
	// ErrNotReady means that there is no such result, or not yet: State tells more.
	ErrNotReady = errors.New("the design is not converted")
	// ErrChanged means that a file is no longer as the index has it.
	ErrChanged = errors.New("the design has just changed")
	// ErrUnavailable means that the converter did not answer twice.
	ErrUnavailable = errors.New("the converter is not available")
	// ErrBusy means that too many exports of the same owner's files wait already.
	ErrBusy = errors.New("too many exports are waiting")
)

// maxExports is how many exports of one owner's files may wait.
const maxExports = 3

// All reasons there are. What the converter says goes into a detail.
const (
	badMesh   = "The converter returned a result that can't be used."
	broke     = "The converter stopped twice while it worked on this design."
	moved     = "The design changed, or could not be read, while it was converted. This is tried again."
	unsaved   = "The result could not be saved. This is tried again."
	tooMuch   = "The design, or the files it links to, are too large."
	tooSlow   = "The conversion took too long."
	tooHeavy  = "The conversion needed too much memory."
	stopped   = "FreeCAD stopped while it worked on this design."
	unopened  = "FreeCAD could not open or convert this design."
	noExport  = "FreeCAD could not make this 3MF."
	linksGone = "Linked files are missing."
)

// Queue converts designs. Its methods ask nobody's permission: give them only a file that the
// store has shown to the person who asks, unaltered. Its Account is the owner's, never the
// viewer's, as results are kept for each owner apart.
type Queue struct {
	client *convert.Client
	lib    *library.Library
	st     *store.Store
	dir    string
	log    zerolog.Logger

	workers           int           // batches at once
	turn              time.Duration // how long a batch may go on while another account waits
	recheck           time.Duration // between looks at everything, in case something was missed or held
	shortest, longest time.Duration // pauses while the converter does not work

	look    chan string // accounts to plan again
	drawing sync.Mutex  // a hostile mesh may take 1 GB to draw, so only one at a time

	mu       sync.Mutex
	designs  map[string]map[string]*design // by account and file ID; a design does not change
	items    map[string]*item              // by account and key
	exports  []*export                     // that wait
	planning map[string]bool               // accounts being planned; true if it must happen once more
	served   map[string]int                // when each account last had its turn
	turns    int
	replies  int // from converters, ever
	pause    time.Duration
	until    time.Time     // the end of the pause
	news     chan struct{} // closed when there may be something to do
	watchers map[*watcher]bool
}

// design is a file with what its result depends on.
type design struct {
	file    store.File
	parts   []part   // the file itself and all that it links to
	missing []string // links that lead to nothing
	item    *item    // nil until the links are known
}

type part struct {
	path, sha256 string
	size         int64
}

// item is a preview, wanted by one design or by several with the same content.
type item struct {
	account, key   string
	status         string
	reason, detail string
	held           bool // it waits for the next recheck
	drops          int  // connections that ended while it was converted
	dropped        int  // what Queue.replies was at the last of them
	doubted        bool // it failed, but perhaps because no converter works
}

type export struct {
	design design
	bodies []string
	tries  int
	done   chan result
}

type result struct {
	data []byte
	err  error
}

// job is a preview, or an export if that is not nil.
type job struct {
	*design
	export *export
	class  int // exports, then current versions, then the others
}

// New prepares a queue that keeps its results in dir, which nothing else may use. Nothing happens
// before Run. The queue is the one reader of lib.Changed; others can use Watch.
func New(client *convert.Client, lib *library.Library, st *store.Store, dir string) *Queue {
	return &Queue{
		client: client, lib: lib, st: st, dir: dir, log: log.Logger,
		workers: 2, // see Client.Batch
		turn:    time.Minute, recheck: 10 * time.Minute, shortest: time.Second, longest: time.Minute,
		look:    make(chan string, 100),
		designs: map[string]map[string]*design{}, items: map[string]*item{}, planning: map[string]bool{},
		served: map[string]int{}, news: make(chan struct{}), watchers: map[*watcher]bool{},
	}
}

// Run converts whatever the index has until ctx ends, and then returns nil. Call it once.
func (q *Queue) Run(ctx context.Context) error {
	if err := os.MkdirAll(q.dir, 0o700); err != nil {
		return err
	}
	var running sync.WaitGroup
	defer running.Wait()
	for range q.workers {
		running.Go(func() {
			for {
				j, ok := q.take(ctx)
				if !ok {
					return
				}
				q.batch(ctx, j)
			}
		})
	}
	tick := time.NewTicker(q.recheck)
	defer tick.Stop()
	var cleaned time.Time
	q.replanAll(ctx, &running)
	for {
		select {
		case <-ctx.Done():
			return nil
		case account := <-q.lib.Changed():
			q.mu.Lock()
			q.note(account) // even if nothing changes here
			q.mu.Unlock()
			q.replan(ctx, &running, account)
		case account := <-q.look:
			q.replan(ctx, &running, account)
		case <-tick.C:
			q.release()
			q.replanAll(ctx, &running)
			if time.Since(cleaned) >= 24*time.Hour {
				cleaned = time.Now()
				q.clean()
			}
		}
	}
}

// release lets everything that was held be tried again.
func (q *Queue) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, it := range q.items {
		it.held = false
	}
	q.wake()
}

func (q *Queue) replanAll(ctx context.Context, running *sync.WaitGroup) {
	accounts, err := q.st.Accounts(ctx)
	if err != nil && ctx.Err() == nil {
		q.log.Err(err).Msg("Can't list the accounts whose designs to convert")
	}
	for _, a := range accounts {
		q.replan(ctx, running, a.ID)
	}
}

// replan plans an account in the background, so that one with huge files holds up no other.
func (q *Queue) replan(ctx context.Context, running *sync.WaitGroup, account string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, busy := q.planning[account]; busy {
		q.planning[account] = true
		return
	}
	q.planning[account] = false
	running.Go(func() {
		for again := true; again; {
			if err := q.plan(ctx, account); err != nil && ctx.Err() == nil {
				q.log.Err(pathless(err)).Str("account", account).Msg("Can't find out what to convert")
			}
			q.mu.Lock()
			if again = q.planning[account] && ctx.Err() == nil; again {
				q.planning[account] = false
			} else {
				delete(q.planning, account)
			}
			q.mu.Unlock()
		}
	})
}

// plan brings the designs of an account in step with the index. Only for a design that is new,
// or depends on something that has changed, are the links read.
func (q *Queue) plan(ctx context.Context, account string) error {
	a, err := q.st.Account(ctx, account)
	if err != nil {
		return err
	}
	if a.Disabled {
		q.mu.Lock()
		defer q.mu.Unlock()
		delete(q.designs, account)
		return nil
	}
	versions, err := q.st.Versions(ctx)
	if err != nil {
		return err
	}
	list, err := q.st.Entries(ctx, account)
	if err != nil {
		return err
	}
	entries := make(map[string]store.Entry, len(list))
	for _, e := range list {
		entries[e.Path] = e
	}

	q.mu.Lock()
	designs := map[string]*design{}
	var unknown []*design
	for _, f := range versions {
		if f.Account != account {
			continue
		}
		d := &design{file: f}
		if old := q.designs[account][f.ID]; old != nil && old.holds(f, entries) {
			d.parts, d.missing, d.item = old.parts, old.missing, old.item
		} else {
			unknown = append(unknown, d)
		}
		designs[f.ID] = d
	}
	q.designs[account] = designs
	q.forget(account)
	q.note(account)
	q.wake()
	q.mu.Unlock()
	if len(unknown) == 0 {
		return nil
	}

	folder, err := q.lib.Folder(a)
	if err != nil {
		return err
	}
	defer folder.Close()
	for _, d := range unknown { // in the order of Versions, so the most wanted first
		known, err := examine(ctx, folder, d.file, entries)
		if err != nil {
			return err
		}
		if known == nil {
			continue
		}
		if known.item == nil {
			known.item = q.itemOf(account, cacheKey(account, "preview", *known))
		}
		q.mu.Lock()
		designs[d.file.ID] = known
		q.note(account)
		q.wake()
		q.mu.Unlock()
	}
	return nil
}

// holds tells whether what is known of a design is still true for f and the index it is from.
func (d *design) holds(f store.File, entries map[string]store.Entry) bool {
	return d.item != nil && d.file.Path == f.Path && d.file.SHA256 == f.SHA256 &&
		!slices.ContainsFunc(d.parts, func(p part) bool { return entries[p.path].SHA256 != p.sha256 }) &&
		!slices.ContainsFunc(d.missing, func(p string) bool { return entries[p].Path != "" })
}

// examine finds what a design depends on. It returns nil while the folder is not as the index
// has it, because the links would belong to other content than the hashes. The index follows, or
// the next recheck comes. A linked file that the index lacks counts as missing.
func examine(ctx context.Context, folder *os.Root, f store.File, entries map[string]store.Entry) (*design, error) {
	d := &design{file: f}
	paths, missing, err := fcstd.Closure(ctx, folder, f.Path)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if errors.Is(err, fcstd.ErrTooMuch) {
		d.item = &item{account: f.Account, status: Failed, reason: tooMuch}
	}
	if err != nil {
		paths, missing = []string{f.Path}, nil // FreeCAD decides what is wrong with it
	}
	for _, p := range missing {
		if entries[p].Path != "" {
			return nil, nil
		}
	}
	d.missing = missing
	for i, p := range paths {
		e := entries[p]
		if i == 0 && e.SHA256 != f.SHA256 {
			return nil, nil
		}
		if e.Path == "" {
			d.missing = append(d.missing, p)
			continue
		}
		if info, err := fcstd.Lstat(folder, p); err != nil || info.Size() != e.Size || !info.ModTime().Equal(e.ModTime) {
			return nil, nil
		}
		d.parts = append(d.parts, part{p, e.SHA256, e.Size})
	}
	return d, nil
}

// itemOf finds the preview for a key, in memory or in the cache, or makes one that waits.
func (q *Queue) itemOf(account, key string) *item {
	id := account + "/" + key
	q.mu.Lock()
	it := q.items[id]
	q.mu.Unlock()
	if it != nil {
		return it
	}
	it = &item{account: account, key: key, status: Waiting}
	if o, err := q.load(it); err == nil {
		it.status, it.reason, it.detail = o.Status, o.Reason, o.Detail
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items[id] = it // only plan adds items, and one account is planned once at a time
	return it
}

// forget drops the items of an account that no design wants. The caller has the lock.
func (q *Queue) forget(account string) {
	wanted := map[*item]bool{}
	for _, d := range q.designs[account] {
		wanted[d.item] = true
	}
	for id, it := range q.items {
		if it.account == account && !wanted[it] {
			delete(q.items, id)
		}
	}
}

// wake tells the workers that there may be something to do. The caller has the lock.
func (q *Queue) wake() {
	close(q.news)
	q.news = make(chan struct{})
}

// waiting gives the most wanted job of each account. The caller has the lock.
func (q *Queue) waiting() map[string]job {
	best := map[string]job{}
	for _, e := range q.exports {
		if account := e.design.file.Account; best[account].design == nil {
			best[account] = job{design: &e.design, export: e}
		}
	}
	for account, designs := range q.designs {
		if best[account].design != nil {
			continue
		}
		for _, d := range designs {
			if d.item == nil || d.item.status != Waiting || d.item.held {
				continue
			}
			j := job{design: d, class: 2}
			if d.file.Current {
				j.class = 1
			}
			if b := best[account]; b.design == nil || j.before(b) {
				best[account] = j
			}
		}
	}
	return best
}

// before puts what broke a connection behind the others, so that it can't stop them.
func (j job) before(b job) bool {
	return cmp.Or(cmp.Compare(j.class, b.class), cmp.Compare(j.item.drops, b.item.drops),
		b.file.ModTime.Compare(j.file.ModTime), cmp.Compare(j.file.ID, b.file.ID)) < 0
}

// claim takes a job out of the queue. The caller has the lock.
func (q *Queue) claim(j job) {
	if j.export != nil {
		q.exports = slices.DeleteFunc(q.exports, func(e *export) bool { return e == j.export })
		return
	}
	j.item.status, j.item.reason, j.item.detail = Running, "", ""
	q.note(j.file.Account)
}

// take waits for the first job of a new batch. Accounts whose best jobs are of one class take
// turns. ok is false when ctx has ended.
func (q *Queue) take(ctx context.Context) (first job, ok bool) {
	for ctx.Err() == nil {
		q.mu.Lock()
		news := q.news
		pause := time.Until(q.until)
		if pause <= 0 {
			for account, j := range q.waiting() {
				if !ok || cmp.Or(cmp.Compare(j.class, first.class), cmp.Compare(q.served[account], q.served[first.file.Account]),
					cmp.Compare(account, first.file.Account)) < 0 {
					first, ok = j, true
				}
			}
		}
		if ok {
			q.claim(first)
			q.turns++
			q.served[first.file.Account] = q.turns
			q.mu.Unlock()
			return first, true
		}
		q.mu.Unlock()
		var over <-chan time.Time
		if pause > 0 {
			over, news = time.After(pause), nil
		}
		select {
		case <-ctx.Done():
		case <-news:
		case <-over:
		}
	}
	return job{}, false
}

// next gives another job for a batch of account. The batch ends early when another account has
// something more urgent, or something as urgent and this one has had its turn.
func (q *Queue) next(account string, started time.Time, n int) (job, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	waiting := q.waiting()
	mine := waiting[account]
	if mine.design == nil || n == convert.MaxBatch {
		return job{}, false
	}
	for other, j := range waiting {
		if other != account && (j.class < mine.class || j.class == mine.class && time.Since(started) >= q.turn) {
			return job{}, false
		}
	}
	q.claim(mine)
	return mine, true
}

// batch converts first, and more of the same account, over one connection. Each job is chosen
// when the one before it is done.
func (q *Queue) batch(ctx context.Context, first job) {
	started, n, worked := time.Now(), 0, false
	current, sent := &first, []*sentFile(nil) // the job without a reply
	requests := func(yield func(convert.Request) bool) {
		for j, ok := first, true; ok; j, ok = q.next(first.file.Account, started, n) {
			n++
			req, files, err := q.open(ctx, j)
			if ctx.Err() != nil { // the queue stops, so what becomes of j does not matter
				closeAll(files)
				return
			}
			if err != nil {
				current = nil
				q.hold(j, err)
				continue
			}
			current, sent = &j, files
			more := yield(req)
			closeAll(files)
			if !more {
				return
			}
		}
	}
	err := q.client.Batch(ctx, requests, func(r convert.Reply) {
		j := *current
		current = nil
		if q.answered(j, sent, r) {
			worked = true
		}
	})
	if err != nil {
		q.disconnected(ctx, current, n > 0, !worked, err)
	}
}

// sentFile hashes what is sent of a file, because the file may have changed since it was indexed.
type sentFile struct {
	*os.File
	want string
	hash hashWriter
	read bool
	err  error
}

func (f *sentFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	f.read = true
	_, _ = f.hash.Write(p[:n])
	if err != nil && !errors.Is(err, io.EOF) {
		f.err = err
	}
	return n, err
}

func closeAll(files []*sentFile) {
	for _, f := range files {
		_ = f.Close()
	}
}

// open opens all files of a job. They must be closed.
func (q *Queue) open(ctx context.Context, j job) (req convert.Request, files []*sentFile, err error) {
	defer func() {
		if err != nil {
			closeAll(files)
			files = nil
		}
	}()
	a, err := q.st.Account(ctx, j.file.Account)
	if err != nil {
		return req, nil, err
	}
	folder, err := q.lib.Folder(a)
	if err != nil {
		return req, nil, err
	}
	defer folder.Close()
	req = convert.Request{ID: j.file.ID, Op: "preview", Main: j.file.Path}
	if j.export != nil {
		req.Op, req.Bodies = "3mf", j.export.bodies
	}
	for _, p := range j.parts {
		f, err := fcstd.Open(folder, p.path)
		if err != nil {
			return req, files, err
		}
		s := &sentFile{File: f, want: p.sha256, hash: newHash()}
		files = append(files, s)
		req.Files = append(req.Files, convert.File{Path: p.path, Data: s, Size: p.size})
	}
	return req, files, nil
}

// answered deals with a reply. It tells whether a converter gave it, and not the client itself.
func (q *Queue) answered(j job, sent []*sentFile, r convert.Reply) bool {
	given := slices.ContainsFunc(sent, func(f *sentFile) bool { return f.read })
	if given {
		q.mu.Lock()
		q.replies++
		q.pause = 0
		for _, it := range q.items {
			if it.doubted { // converters do work, so it deserves another try
				it.status, it.reason, it.doubted, it.drops = Waiting, "", false, 1
				q.note(it.account)
			}
		}
		q.mu.Unlock()
	}
	// The client refuses a request that is too large before it reads anything. That depends only on
	// sizes in the index. Any other result counts only if exactly the indexed content was sent.
	if given || r.Reason != "failed" {
		for _, f := range sent {
			if f.err != nil || f.hash.sum() != f.want {
				q.hold(j, f.err)
				return given
			}
		}
	}
	if j.export != nil {
		j.export.finish(r)
	} else {
		q.keep(j, r)
	}
	return given
}

func (e *export) finish(r convert.Reply) {
	switch {
	case r.Reason != "":
		reason := reasonFor(r)
		if reason == unopened {
			reason = noExport
		}
		e.done <- result{err: &ExportError{reason, r.Detail}}
	case !bytes.HasPrefix(r.Data, []byte("PK\x03\x04")):
		e.done <- result{err: &ExportError{badMesh, ""}}
	default:
		e.done <- result{data: r.Data}
	}
}

// hold puts a job aside whose files are not as the index has them. The index follows, usually.
func (q *Queue) hold(j job, err error) {
	q.log.Warn().AnErr("cause", pathless(err)).Str("account", j.file.Account).Str("file", j.file.ID).
		Msg("A design changed, or can't be read, so it is not converted now")
	if j.export != nil {
		j.export.done <- result{err: ErrChanged}
		return
	}
	q.settle(j.item, outcome{Status: Waiting, Reason: moved}, true)
}

// settle gives an item its new status.
func (q *Queue) settle(it *item, o outcome, held bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	it.status, it.reason, it.detail, it.held, it.drops = o.Status, o.Reason, o.Detail, held, 0
	q.note(it.account)
}

// disconnected deals with a connection that failed, or ended without a reply for j. If the files
// of j were being sent, the design may be the cause, so it gets one more try. It is given up for
// good only if a converter has answered something between the two: otherwise the converter itself
// may be broken, and no design must be blamed for that. The others of the batch just wait again.
func (q *Queue) disconnected(ctx context.Context, j *job, sending, idle bool, err error) {
	stopping := ctx.Err() != nil
	giveUp := false
	q.mu.Lock()
	defer func() {
		q.mu.Unlock()
		if giveUp {
			q.save(*j, outcome{Status: Failed, Reason: broke}, nil, nil)
		}
	}()
	if !stopping {
		q.log.Warn().Err(err).Msg("A connection to the converter failed")
		if idle {
			q.pause = min(max(2*q.pause, q.shortest), q.longest)
			q.until = time.Now().Add(q.pause)
		}
	}
	defer q.wake()
	if j == nil {
		return
	}
	if e := j.export; e != nil {
		if e.tries++; e.tries < 2 || stopping {
			q.exports = append([]*export{e}, q.exports...)
		} else {
			e.done <- result{err: ErrUnavailable}
		}
		return
	}
	it := j.item
	it.status = Waiting
	if sending && !stopping {
		proven := it.drops > 0 && q.replies > it.dropped
		it.drops++
		it.dropped = q.replies
		switch {
		case it.drops < 2:
		case proven:
			giveUp = true
			it.status = Running // until it is saved
		default:
			it.status, it.reason, it.doubted = Failed, broke, true
		}
	}
	q.note(it.account)
}

// find gives what is known of exactly this content of a file. The caller has the lock.
func (q *Queue) find(file store.File) *design {
	d := q.designs[file.Account][file.ID]
	if d == nil || d.item == nil || d.file.SHA256 != file.SHA256 {
		return nil
	}
	return d
}

// State tells how far a file is. A design whose links lead nowhere is converted without them, and
// Reason says so.
func (q *Queue) State(file store.File) State {
	q.mu.Lock()
	d := q.find(file)
	if d == nil {
		q.mu.Unlock()
		return State{Status: Waiting}
	}
	it := d.item
	s := State{Status: it.status, Reason: it.reason, Detail: it.detail}
	q.mu.Unlock()

	if s.Status == Ready || s.Status == Empty {
		o, err := q.load(it)
		if err != nil {
			q.lost(it, err)
			return State{Status: Waiting}
		}
		s.Bodies = o.Bodies
	}
	if len(d.missing) > 0 && s.Status != Waiting && s.Status != Running {
		s.Reason = strings.TrimSpace(s.Reason + " " + linksGone)
		s.Detail = strings.TrimSpace(s.Detail + "\n" + missingLinks(d.missing))
	}
	return s
}

// Mesh opens the preview of a file, compressed with gzip, or gives ErrNotReady.
func (q *Queue) Mesh(file store.File) (io.ReadSeekCloser, error) { return q.result(file, meshExt) }

// Thumbnail opens the picture of a file, a PNG, or gives ErrNotReady.
func (q *Queue) Thumbnail(file store.File) (io.ReadSeekCloser, error) {
	return q.result(file, pictureExt)
}

// Retry converts a file again if that failed. Only its owner may ask for that.
func (q *Queue) Retry(file store.File) {
	q.mu.Lock()
	defer q.mu.Unlock()
	d := q.find(file)
	if d == nil || d.item.status != Failed && !d.item.held {
		return
	}
	it := d.item
	if it.key == "" { // its links were too much
		q.designs[file.Account][file.ID] = &design{file: d.file}
		select {
		case q.look <- file.Account:
		default: // the next recheck finds it
		}
		return
	}
	q.drop(it)
	it.status, it.reason, it.detail, it.held, it.drops, it.doubted = Waiting, "", "", false, 0, false
	q.note(it.account)
	q.wake()
}

// Export makes a 3MF of some bodies of a file, named as in State. The result can be hundreds of
// megabytes, and is not kept. An error is ctx's, one of those above, or an *ExportError. Account is
// the owner's here too, so ErrBusy counts the exports of everyone who asks for that owner's files.
func (q *Queue) Export(ctx context.Context, file store.File, bodies []string) ([]byte, error) {
	if len(bodies) == 0 {
		return nil, &ExportError{noExport, "No bodies were chosen."}
	}
	q.mu.Lock()
	d := q.find(file)
	if d == nil || d.item.key == "" {
		q.mu.Unlock()
		return nil, ErrNotReady
	}
	n := 0
	for _, e := range q.exports {
		if e.design.file.Account == file.Account {
			n++
		}
	}
	if n >= maxExports {
		q.mu.Unlock()
		return nil, ErrBusy
	}
	e := &export{design: *d, bodies: slices.Clone(bodies), done: make(chan result, 1)}
	q.exports = append(q.exports, e)
	q.wake()
	q.mu.Unlock()
	select {
	case r := <-e.done:
		return r.data, r.err
	case <-ctx.Done():
		q.mu.Lock()
		defer q.mu.Unlock()
		q.exports = slices.DeleteFunc(q.exports, func(other *export) bool { return other == e })
		return nil, ctx.Err()
	}
}

// watcher is one reader of Watch.
type watcher struct {
	pending []string
	wake    chan struct{}
}

// Watch gives the ID of an account each time its index, its library.Problem, or the State of one
// of its files has changed. Each reader gets all of them; changes that it has not received yet
// are given once. The channel is closed after ctx has ended.
func (q *Queue) Watch(ctx context.Context) <-chan string {
	w := &watcher{wake: make(chan struct{}, 1)}
	q.mu.Lock()
	q.watchers[w] = true
	q.mu.Unlock()
	out := make(chan string)
	go func() {
		defer close(out)
		defer func() {
			q.mu.Lock()
			defer q.mu.Unlock()
			delete(q.watchers, w)
		}()
		for {
			q.mu.Lock()
			var first string
			if len(w.pending) > 0 {
				first, w.pending = w.pending[0], w.pending[1:]
			}
			q.mu.Unlock()
			if first == "" {
				select {
				case <-ctx.Done():
					return
				case <-w.wake:
				}
				continue
			}
			select {
			case <-ctx.Done():
				return
			case out <- first:
			}
		}
	}()
	return out
}

// note tells every watcher. The caller has the lock.
func (q *Queue) note(account string) {
	for w := range q.watchers {
		if !slices.Contains(w.pending, account) {
			w.pending = append(w.pending, account)
		}
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}
