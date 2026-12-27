// Package work sends designs to the converter, the most wanted first, and keeps what it makes of them.
package work

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path"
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
	// ErrUnavailable means that the converter did not answer twice, or that the queue has ended.
	ErrUnavailable = errors.New("the converter is not available")
	// ErrBusy means that too many exports of the same owner's files wait already.
	ErrBusy = errors.New("too many exports are waiting")
)

// maxExports is how many exports of one owner's files may wait.
const maxExports = 3

// All reasons there are. What the converter says goes into a detail.
const (
	badMesh = "The converter returned a result that can't be used."
	broke   = "The converter stopped twice while it worked on this design."
	moved   = "The design changed, or could not be read, while it was converted. This is tried again."
	// The next is no fault of the design's, as far as is known.
	notWorking = "The converter is not working. This is tried again."
	unsaved    = "The result could not be saved. This is tried again."
	tooMuch    = "The design, or the files it links to, are too large."
	tooSlow    = "The conversion took too long."
	tooHeavy   = "The conversion needed too much memory."
	stopped    = "FreeCAD stopped while it worked on this design."
	unopened   = "FreeCAD could not open or convert this design."
	noExport   = "FreeCAD could not make this 3MF."
	linksGone  = "Linked files are missing."
)

// Queue converts designs. Its methods, but for Export, ask nobody's permission: give them only a file that
// the store has shown to the person who asks, unaltered. Its Account is the owner's, never the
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
	probe             time.Duration // between tests of a cache that can't be written
	shortest, longest time.Duration // pauses of an account after a connection without a reply

	filling io.Reader     // what the test of the cache writes
	look    chan string   // accounts to plan again
	ended   chan struct{} // closed when Run ends
	drawing sync.Mutex    // a hostile mesh may take 1 GB to draw, so only one at a time

	mu        sync.Mutex
	designs   map[string]map[string]*design // by account and file ID; a design does not change
	items     map[string]*item              // by account and key
	exports   []*export                     // that wait
	running   int                           // exports at work
	planning  map[string]bool               // accounts being planned; true if it must happen once more
	served    map[string]int                // when each account last had its turn
	turns     int
	replies   int // from converters, ever
	failures  Failures
	pauses    map[string]pause
	unsaved   int           // the size of a result that could not be saved, while no other can be either, or 0
	unsavedOf string        // whose it was
	testing   bool          // the cache, now
	news      chan struct{} // closed when there may be something to do
	watchers  map[*watcher]bool
}

// pause keeps the previews of an account waiting.
type pause struct {
	length time.Duration
	until  time.Time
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
	drops          int  // connections that ended while it was converted, since one last worked
	dropped        int  // what Queue.replies was at the last of them
	rounds         int  // how often a converter has worked again after they had ended like that
	unread         bool // its result is there but can't be read, which the log has
	doubted        bool // it broke connections, but perhaps because no converter works
}

type export struct {
	design design
	viewer string // the account that asked for it
	bodies []convert.Chosen
	tries  int
	gone   bool // nobody waits for it any more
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
		turn:    time.Minute, recheck: 10 * time.Minute, probe: time.Minute, shortest: time.Second, longest: time.Minute,
		filling: zeros{}, look: make(chan string, 100), ended: make(chan struct{}),
		designs: map[string]map[string]*design{}, items: map[string]*item{}, planning: map[string]bool{},
		pauses: map[string]pause{},
		served: map[string]int{}, news: make(chan struct{}), watchers: map[*watcher]bool{},
	}
}

// Run converts whatever the index has until ctx ends, and then returns nil. Call it once.
func (q *Queue) Run(ctx context.Context) error {
	var running sync.WaitGroup
	defer running.Wait()
	defer close(q.ended)
	if err := os.MkdirAll(q.dir, 0o700); err != nil {
		return err
	}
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
	probe := time.NewTicker(q.probe)
	defer probe.Stop()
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
		case <-probe.C:
			q.mu.Lock()
			test := q.unsaved > 0 && !q.testing
			q.testing = q.testing || test
			q.mu.Unlock()
			if test {
				running.Go(func() { q.testCache(ctx) }) // a slow disk must not hold up the rest here
			}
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

// release lets everything that was held be tried again, and one of the designs that broke the
// converter, or met a broken one: if it works again, answered releases the rest.
func (q *Queue) release() {
	q.mu.Lock()
	defer q.mu.Unlock()
	var first *item
	for _, it := range q.items {
		it.held = false
		if it.doubted && (first == nil || it.drops < first.drops) { // so that each has its turn
			first = it
		}
	}
	if first != nil {
		first.doubted = false
	}
	q.wake()
}

// Problem says why nothing is converted at all, or "". It is about the server, not about any
// account.
func (q *Queue) Problem() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.unsaved > 0 {
		return "The results of conversions can't be saved, so no design is converted for now."
	}
	return ""
}

// Failures counts what has gone wrong since the start.
type Failures struct {
	Designs     int // conversions that ended without a preview; one that is tried again can count again
	Connections int // to the converter, that could not be made or broke off
}

// Failures tells a bad design from a broken converter.
func (q *Queue) Failures() Failures {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.failures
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

// plan brings the designs of an account in step with the index.
func (q *Queue) plan(ctx context.Context, account string) error {
	a, err := q.st.Account(ctx, account)
	if err != nil {
		return err
	}
	if a.Disabled {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.leave(account)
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
	q.mu.Unlock()
	if len(unknown) == 0 {
		return nil
	}

	folder, err := q.lib.Folder(a)
	if err != nil {
		return err
	}
	defer folder.Close()
	var unread error
	for _, d := range unknown { // in the order of Versions, so the most wanted first
		if ctx.Err() != nil {
			return ctx.Err()
		}
		known := examine(folder, d.file, entries)
		if known == nil {
			continue
		}
		if known.item == nil {
			if known.item, err = q.itemOf(account, cacheKey(account, "preview", *known)); err != nil {
				unread = err // the others may be fine
				continue
			}
		}
		q.mu.Lock()
		designs[d.file.ID] = known
		q.note(account)
		if known.item.status == Waiting { // a wake makes the workers look at everything
			q.wake()
		}
		q.mu.Unlock()
	}
	return unread
}

// holds tells whether what is known of a design is still true for f and the index it is from.
func (d *design) holds(f store.File, entries map[string]store.Entry) bool {
	return d.item != nil && d.file.Path == f.Path && d.file.Same(f) &&
		!slices.ContainsFunc(d.parts, func(p part) bool { return entries[p.path].SHA256 != p.sha256 }) &&
		!slices.ContainsFunc(d.missing, func(p string) bool { return entries[p].Path != "" })
}

// examine finds what a design depends on: only its Links, as the store decides by those who may have
// the result. It returns nil while the folder is not as the index has it. The index follows, or the next
// recheck comes. A linked file that the index lacks counts as missing.
func examine(folder *os.Root, f store.File, entries map[string]store.Entry) *design {
	d := &design{file: f}
	for i, p := range append([]string{f.Path}, f.Links...) {
		e, listed := entries[p]
		switch {
		case p == fcstd.TooMuch:
			d.item = &item{account: f.Account, status: Failed, reason: tooMuch}
			d.parts, d.missing = nil, nil
			return d
		case i > 0 && !fcstd.IsPath(p): // FreeCAD decides what is wrong with it, without any more files
			continue
		case i == 0 && e.SHA256 != f.SHA256:
			return nil
		case !listed:
			d.missing = append(d.missing, p)
			continue
		}
		if info, err := fcstd.Lstat(folder, p); err != nil || info.Size() != e.Size || !sameTime(info.ModTime(), e.ModTime) {
			return nil
		}
		d.parts = append(d.parts, part{p, e.SHA256, e.Size})
	}
	return d
}

// sameTime compares a file's time with the store's, which has no time for the start of 1970.
func sameTime(file, indexed time.Time) bool {
	return file.Equal(indexed) || indexed.IsZero() && file.UnixNano() == 0
}

// itemOf finds the preview for a key, in memory or in the cache, or makes one that waits.
func (q *Queue) itemOf(account, key string) (*item, error) {
	id := account + "/" + key
	q.mu.Lock()
	it := q.items[id]
	q.mu.Unlock()
	if it != nil {
		return it, nil
	}
	it = &item{account: account, key: key, status: Waiting}
	switch o, err := q.load(it); {
	case err == nil:
		it.status, it.reason, it.detail = o.Status, o.Reason, o.Detail
	case !isLost(err):
		return nil, err // the result may well be there, so the next recheck looks again
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.items[id] = it // only plan adds items, and one account is planned once at a time
	return it, nil
}

// leave drops all that is known of an account. The caller has the lock.
func (q *Queue) leave(account string) {
	delete(q.designs, account)
	q.forget(account)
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

// waiting gives the most wanted job of each account that may start one. The caller has the lock.
func (q *Queue) waiting() map[string]job {
	best := map[string]job{}
	for account, designs := range q.designs {
		if q.unsaved > 0 || time.Until(q.pauses[account].until) > 0 {
			continue
		}
		for _, d := range designs {
			if d.item == nil || d.item.status != Waiting || d.item.held || d.item.doubted {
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
	// However many ask for exports, one place is left for previews while any wait.
	if q.running > 0 && len(best) > 0 {
		return best
	}
	for _, e := range q.exports {
		if account := e.design.file.Account; best[account].export == nil {
			best[account] = job{design: &e.design, export: e}
		}
	}
	return best
}

// foreign tells whether somebody else than the owner asked for a job. It gets a connection of its own: a
// design that has taken its converter over could put into the answer whatever it finds there.
func (j job) foreign() bool { return j.export != nil && j.export.viewer != j.file.Account }

// mayMeet tells whether two jobs of an owner may share a connection. What others see of a design is no less
// an answer to them, so a private design and a shared one may not either.
func (j job) mayMeet(k job) bool {
	return !j.foreign() && !k.foreign() && j.shared() == k.shared()
}

// shared is as of the last plan.
func (d *design) shared() bool { return d.file.Shared != nil && *d.file.Shared }

// before puts what broke a connection behind the others, so that it can't stop them.
func (j job) before(b job) bool {
	return cmp.Or(cmp.Compare(j.class, b.class), cmp.Compare(j.item.drops, b.item.drops),
		b.file.ModTime.Compare(j.file.ModTime), cmp.Compare(j.file.ID, b.file.ID)) < 0
}

// claim takes a job out of the queue. The caller has the lock.
func (q *Queue) claim(j job) {
	if j.export != nil {
		q.exports = slices.DeleteFunc(q.exports, func(e *export) bool { return e == j.export })
		q.running++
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
		for account, j := range q.waiting() {
			if !ok || cmp.Or(cmp.Compare(j.class, first.class), cmp.Compare(q.served[account], q.served[first.file.Account]),
				cmp.Compare(account, first.file.Account)) < 0 {
				first, ok = j, true
			}
		}
		if ok {
			q.claim(first)
			q.turns++
			q.served[first.file.Account] = q.turns
			q.mu.Unlock()
			return first, true
		}
		var over <-chan time.Time // the first end of a pause
		shortest := time.Duration(0)
		for _, p := range q.pauses {
			if left := time.Until(p.until); left > 0 && (over == nil || left < shortest) {
				over, shortest = time.After(left), left
			}
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-news:
		case <-over:
		}
	}
	return job{}, false
}

// next gives another job for the batch that first began, of the same account. The batch ends early when
// the two may not meet, or when another account has something more urgent, or something as urgent and this
// one has had its turn.
func (q *Queue) next(first job, started time.Time, n int) (job, bool) {
	account := first.file.Account
	q.mu.Lock()
	defer q.mu.Unlock()
	waiting := q.waiting()
	mine := waiting[account]
	if mine.design == nil || n == convert.MaxBatch || !first.mayMeet(mine) {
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
		for j, ok := first, true; ok; j, ok = q.next(first, started, n) {
			n++
			req, files, err := q.open(ctx, j)
			if ctx.Err() != nil { // the queue stops, so what becomes of j does not matter
				closeAll(files)
				return
			}
			if err != nil {
				current = nil
				q.over(j)
				q.hold(j, err)
				continue
			}
			current, sent = &j, files
			more := yield(req)
			q.over(j)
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
		q.disconnected(ctx, first.file.Account, current, n > 0, !worked, err)
	}
}

// over notes that a job has left its place.
func (q *Queue) over(j job) {
	if j.export == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.running--
	if len(q.exports) > 0 {
		q.wake()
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

var errDisabled = errors.New("the account is disabled")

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
	if a.Disabled {
		return req, nil, errDisabled
	}
	if j.foreign() { // it may have waited long
		now, err := q.st.File(ctx, store.Viewer{Account: j.export.viewer}, j.file.ID)
		if err != nil {
			return req, nil, err
		}
		if !now.Same(j.file) {
			return req, nil, ErrChanged
		}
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
		paused := len(q.pauses) > 0
		clear(q.pauses)
		for _, it := range q.items {
			if it.doubted { // a converter works, so what happened before proves nothing
				it.reason, it.doubted, it.drops = "", false, 0
				it.rounds++
				q.note(it.account)
				paused = true
			}
		}
		if paused {
			q.wake()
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
	case !is3MF(r.Data):
		e.done <- result{err: &ExportError{badMesh, ""}}
	default:
		e.done <- result{data: r.Data}
	}
}

// is3MF tells whether data can be a 3MF, and is no design under another name.
func is3MF(data []byte) bool {
	members, err := fcstd.Members(bytes.NewReader(data), int64(len(data)))
	return err == nil && bytes.HasPrefix(data, []byte("PK\x03\x04")) &&
		slices.Contains(members, "3D/3dmodel.model") && slices.Contains(members, "[Content_Types].xml") &&
		!slices.ContainsFunc(members, func(m string) bool { return strings.EqualFold(path.Base(m), "Document.xml") })
}

// hold puts a job aside whose files are not as the index has them. The index follows, usually.
func (q *Queue) hold(j job, err error) {
	if errors.Is(err, errDisabled) {
		q.mu.Lock()
		q.leave(j.file.Account)
		if j.export == nil {
			j.item.status = Waiting
		}
		q.mu.Unlock()
		if j.export != nil {
			j.export.done <- result{err: ErrNotReady}
		}
		return
	}
	if errors.Is(err, store.ErrNotFound) && j.foreign() {
		j.export.done <- result{err: store.ErrNotFound}
		return
	}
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
	it.status, it.reason, it.detail, it.held, it.drops, it.rounds = o.Status, o.Reason, o.Detail, held, 0, 0
	q.note(it.account)
}

// disconnected deals with a connection that failed, or ended without a reply for j. If the files
// of j were being sent, the design may be the cause, so it gets one more try. It is given up for
// good only if a converter has answered something between the two: otherwise the converter itself
// may be broken, and no design must be blamed for that; see release. One that was doubted for that, twice, while
// converters worked again after each time, is no victim of an outage either. The others of the batch just
// wait again. After a connection without any reply, the account's previews pause.
func (q *Queue) disconnected(ctx context.Context, account string, j *job, sending, idle bool, err error) {
	if j != nil && !sending {
		q.over(*j)
	}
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
		q.failures.Connections++
		if idle {
			length := min(max(2*q.pauses[account].length, q.shortest), q.longest)
			q.pauses[account] = pause{length, time.Now().Add(length)}
		}
	}
	defer q.wake()
	if j == nil {
		return
	}
	if e := j.export; e != nil {
		if e.tries++; e.gone || stopping {
			return
		} else if e.tries < 2 {
			q.exports = append([]*export{e}, q.exports...)
		} else {
			e.done <- result{err: ErrUnavailable}
		}
		return
	}
	it := j.item
	it.status = Waiting
	if sending && !stopping {
		proven := it.drops > 0 && q.replies > it.dropped || it.rounds >= 2
		it.drops++
		it.dropped = q.replies
		switch {
		case it.drops < 2:
		case proven:
			giveUp = true
			it.status = Running // until it is saved
		default:
			it.reason, it.doubted = notWorking, true
		}
	}
	q.note(it.account)
}

// find gives what is known of exactly this content of a file, with exactly these links: a result of others is
// not what the store has let its viewer see. The caller has the lock.
func (q *Queue) find(file store.File) *design {
	d := q.designs[file.Account][file.ID]
	if d == nil || d.item == nil || !d.file.Same(file) {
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
		if err != nil && q.lost(it, err) {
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

// Mesh opens the preview of a file, compressed with gzip, or gives ErrNotReady. Another error means
// that the cache can't be read just now.
func (q *Queue) Mesh(file store.File) (io.ReadSeekCloser, error) { return q.result(file, meshExt) }

// Thumbnail opens the picture of a file, a PNG, with the errors of Mesh.
func (q *Queue) Thumbnail(file store.File) (io.ReadSeekCloser, error) {
	return q.result(file, pictureExt)
}

// Retry converts a file again if that failed. Only its owner may ask for that.
func (q *Queue) Retry(file store.File) {
	q.mu.Lock()
	defer q.mu.Unlock()
	d := q.find(file)
	if d == nil || d.item.status != Failed && !d.item.held && !d.item.doubted {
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
	it.status, it.reason, it.detail, it.held, it.drops, it.rounds, it.doubted = Waiting, "", "", false, 0, 0, false
	delete(q.pauses, it.account)
	q.note(it.account)
	q.wake()
}

// Export makes a 3MF of some bodies of a file, named as in State. It has their labels, which for a link
// is often the name of the part it leads to, unless bodies has others. viewer is the account that asks.
// The result can be hundreds of megabytes, and is not kept. An error is ctx's, one of those above, store.ErrNotFound if
// viewer may no longer have it, or an *ExportError. Account is
// the owner's here too, so ErrBusy counts the exports of everyone who asks for that owner's files.
func (q *Queue) Export(ctx context.Context, viewer string, file store.File, bodies []convert.Chosen) ([]byte, error) {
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
	e := &export{design: *d, viewer: viewer, bodies: slices.Clone(bodies), done: make(chan result, 1)}
	q.exports = append(q.exports, e)
	q.wake()
	q.mu.Unlock()
	var err error
	select {
	case r := <-e.done:
		return r.data, r.err
	case <-ctx.Done():
		err = ctx.Err()
	case <-q.ended:
		err = ErrUnavailable
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	e.gone = true
	q.exports = slices.DeleteFunc(q.exports, func(other *export) bool { return other == e })
	return nil, err
}

// Note tells every reader of Watch of a change to an account's designs that is none of files, such as
// a tag. The queue looks again too at what of them is shared.
func (q *Queue) Note(account string) {
	select {
	case q.look <- account:
	default: // the next recheck finds it
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.note(account)
}

// watcher is one reader of Watch.
type watcher struct {
	pending []string
	wake    chan struct{}
}

// Watch gives the ID of an account each time its index, its library.Problem, or the State of one
// of its files has changed, and after each Note. Each reader gets all of them; changes that it has not received yet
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
