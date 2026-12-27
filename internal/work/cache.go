package work

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/mesh"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// converterVersion is part of every key. Change it when the converter, or the drawing of
// thumbnails, makes something else of the same design: then everything is converted again.
const converterVersion = "2"

// A result is up to three files in the account's folder, named by the key.
const (
	outcomeExt = ".json" // written last: without it there is no result
	meshExt    = ".mesh.gz"
	pictureExt = ".png"
	tmpPrefix  = "tmp-"
)

const (
	picture   = 400  // pixels
	maxBodies = 1000 // of one design; the largest real one has a few dozen
	maxName   = 200  // bytes, of a body
)

// outcome is what is kept of a conversion besides the mesh and the picture.
type outcome struct {
	Main           string // SHA-256 of the design itself
	Status         string
	Reason, Detail string // as in State
	Bodies         []convert.Body
}

type hashWriter struct{ hash.Hash }

func newHash() hashWriter { return hashWriter{sha256.New()} }

func (h hashWriter) sum() string { return hex.EncodeToString(h.Sum(nil)) }

// cacheKey names a result by everything it depends on. Of the paths it is only those of the links,
// from the design, so that a folder can move without its designs being converted again.
func cacheKey(account, op string, d design) string {
	h := newHash()
	fmt.Fprintf(h, "%q", []string{account, op, converterVersion})
	for i, p := range d.parts {
		from := ""
		if i > 0 {
			from = relative(d.parts[0].path, p.path)
		}
		fmt.Fprintf(h, "%q", []string{from, p.sha256})
	}
	for _, p := range d.missing {
		fmt.Fprintf(h, "%q", []string{relative(d.parts[0].path, p)})
	}
	return h.sum()
}

func relative(design, link string) string {
	if r, err := filepath.Rel(path.Dir(design), link); err == nil {
		return r
	}
	return link // absolute, or out of the library
}

func (q *Queue) name(it *item, ext string) string {
	return filepath.Join(q.dir, it.account, it.key+ext)
}

func (q *Queue) load(it *item) (outcome, error) { return readOutcome(q.name(it, outcomeExt)) }

func readOutcome(name string) (o outcome, err error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return o, err
	}
	if err := json.Unmarshal(b, &o); err != nil {
		return o, errInvalid // err may quote the file
	}
	if !slices.Contains([]string{Ready, Empty, Failed}, o.Status) {
		return o, errInvalid
	}
	return o, nil
}

var errInvalid = errors.New("not a result of a conversion")

// isLost tells whether a result is surely gone, and not only out of reach for now.
func isLost(err error) bool { return errors.Is(err, fs.ErrNotExist) || errors.Is(err, errInvalid) }

// keep turns a reply into a result.
func (q *Queue) keep(j job, r convert.Reply) {
	o := outcome{Status: Ready, Bodies: believable(r.Bodies)}
	var compressed, drawn []byte
	switch r.Reason {
	case "":
		var err error
		if compressed, drawn, err = q.draw(r.Data); err != nil {
			q.log.Warn().Err(err).Str("account", j.file.Account).Str("file", j.file.ID).Msg("The converter returned a bad mesh")
			o = outcome{Status: Failed, Reason: badMesh}
		}
	case "empty":
		o.Status = Empty
	default:
		o = outcome{Status: Failed, Reason: reasonFor(r), Detail: r.Detail}
	}
	q.save(j, o, compressed, drawn)
}

// draw checks a mesh, and gives it compressed and as a picture.
func (q *Queue) draw(raw []byte) (compressed, drawn []byte, err error) {
	q.drawing.Lock()
	defer q.drawing.Unlock()
	m, err := mesh.Decode(raw)
	if err != nil {
		return nil, nil, err
	}
	var p, z bytes.Buffer
	if err := png.Encode(&p, m.Thumbnail(picture)); err != nil {
		return nil, nil, err
	}
	w := gzip.NewWriter(&z)
	_, _ = w.Write(raw) // a Buffer takes everything
	_ = w.Close()
	return z.Bytes(), p.Bytes(), nil
}

// save writes a result, and gives the item its status.
func (q *Queue) save(j job, o outcome, compressed, drawn []byte) {
	o.Main = j.file.SHA256
	b, err := json.Marshal(o)
	if err == nil && o.Status == Ready {
		err = errors.Join(q.write(j.item, meshExt, compressed), q.write(j.item, pictureExt, drawn))
	}
	if err == nil {
		err = q.write(j.item, outcomeExt, b)
	}
	if err != nil {
		q.mu.Lock()
		if q.unsaved == 0 {
			q.log.Err(pathless(err)).Str("account", j.file.Account).Msg("Can't write to the cache, so nothing is converted until that works")
		}
		q.unsaved, q.unsavedOf = max(q.unsaved, len(compressed), len(drawn), len(b), 1), j.file.Account
		q.mu.Unlock()
		q.settle(j.item, outcome{Status: Waiting, Reason: unsaved}, false)
		return
	}
	if o.Status == Failed {
		q.mu.Lock()
		q.failures.Designs++
		q.mu.Unlock()
	}
	q.settle(j.item, o, false)
}

// testCache lets conversions go on once a file can be written like the one that could not be. It is
// as large, because a full disk may still take a small one.
func (q *Queue) testCache(ctx context.Context) {
	defer func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		q.testing = false
	}()
	q.mu.Lock()
	size, account := q.unsaved, q.unsavedOf
	q.mu.Unlock()
	name, err := writeTemp(filepath.Join(q.dir, account), io.LimitReader(untilDone{ctx, q.filling}, int64(size)))
	if err != nil {
		return
	}
	_ = os.Remove(name)
	q.log.Info().Msg("The cache can be written again")
	q.mu.Lock()
	defer q.mu.Unlock()
	q.unsaved = 0
	q.wake()
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// untilDone reads until its context ends.
type untilDone struct {
	ctx context.Context
	r   io.Reader
}

func (u untilDone) Read(p []byte) (int, error) {
	if err := u.ctx.Err(); err != nil {
		return 0, err
	}
	return u.r.Read(p)
}

// write puts a file in the cache in one step.
func (q *Queue) write(it *item, ext string, content []byte) error {
	name := q.name(it, ext)
	tmp, err := writeTemp(filepath.Dir(name), bytes.NewReader(content))
	if err != nil {
		return err
	}
	if err := os.Rename(tmp, name); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func writeTemp(dir string, content io.Reader) (name string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, tmpPrefix)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, content)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(f.Name())
	}
	return f.Name(), err
}

func (q *Queue) result(file store.File, ext string) (io.ReadSeekCloser, error) {
	q.mu.Lock()
	d := q.find(file)
	ready := d != nil && d.item.status == Ready
	q.mu.Unlock()
	if !ready {
		return nil, ErrNotReady
	}
	f, err := os.Open(q.name(d.item, ext))
	if err != nil {
		if q.lost(d.item, err) {
			return nil, ErrNotReady
		}
		return nil, fmt.Errorf("reading the cache: %w", pathless(err))
	}
	return f, nil
}

// lost converts a design again if err means that its result is no longer in the cache. Another
// error it logs once for each result, as many requests can meet it.
func (q *Queue) lost(it *item, err error) bool {
	gone := isLost(err)
	q.mu.Lock()
	defer q.mu.Unlock()
	if gone || !it.unread {
		q.log.Warn().Err(pathless(err)).Str("account", it.account).Msg("A result can't be read from the cache")
	}
	it.unread = !gone
	if gone && (it.status == Ready || it.status == Empty) {
		it.status = Waiting
		q.note(it.account)
		q.wake()
	}
	return gone
}

// drop removes the outcome of an item.
func (q *Queue) drop(it *item) {
	if err := os.Remove(q.name(it, outcomeExt)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		q.log.Err(pathless(err)).Str("account", it.account).Msg("Can't remove a result from the cache")
	}
}

// ForgetFailures removes the outcomes that say Failed from a cache, so that the next server tries those
// designs again. No server may be using it.
func ForgetFailures(dir string) (n int, err error) {
	names, err := filepath.Glob(filepath.Join(dir, "*", "*"+outcomeExt))
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		if o, err := readOutcome(name); err != nil || o.Status != Failed {
			continue
		}
		if err := os.Remove(name); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// clean removes results that no design in the index has. It leaves alone the accounts whose
// designs it doesn't know, and whatever is so new that it may belong to a design just now.
func (q *Queue) clean() {
	type use struct{ keys, unknown map[string]bool }
	uses := map[string]use{}
	q.mu.Lock()
	for account, designs := range q.designs {
		u := use{map[string]bool{}, map[string]bool{}}
		for _, d := range designs {
			if d.item == nil || d.item.key == "" {
				u.unknown[d.file.SHA256] = true // which of its results it needs will show later
			} else {
				u.keys[d.item.key] = true
			}
		}
		uses[account] = u
	}
	q.mu.Unlock()

	removed := 0
	for account, u := range uses {
		dir := filepath.Join(q.dir, account)
		files, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			q.log.Err(pathless(err)).Str("account", account).Msg("Can't clean the cache")
		}
		keep := map[string]bool{}
		for _, f := range files {
			key, _, _ := strings.Cut(f.Name(), ".")
			if _, known := keep[key]; !known {
				keep[key] = u.keys[key]
				if !keep[key] && len(u.unknown) > 0 {
					o, err := readOutcome(filepath.Join(dir, key+outcomeExt))
					keep[key] = err == nil && u.unknown[o.Main]
				}
			}
			info, err := f.Info()
			if keep[key] || err != nil || time.Since(info.ModTime()) < time.Hour {
				continue
			}
			if os.Remove(filepath.Join(dir, f.Name())) == nil {
				removed++
			}
		}
	}
	q.log.Info().Int("files", removed).Msg("Cleaned the cache")
}

// reasonFor sorts a failure by the texts that converter/worker.py and the client have for it. A
// design can make up any text, and so choose the reason, but not its words.
func reasonFor(r convert.Reply) string {
	switch {
	case r.Reason == "timeout":
		return tooSlow
	case r.Detail == "FreeCAD needed too much memory":
		return tooHeavy
	case strings.HasPrefix(r.Detail, "FreeCAD stopped"):
		return stopped
	case strings.Contains(r.Detail, "too large") || strings.Contains(r.Detail, "over 500 MB"):
		return tooMuch
	}
	return unopened
}

// missingLinks names some of the links that lead nowhere.
func missingLinks(links []string) string {
	const most = 10
	text := "Missing:"
	for _, l := range links[:min(most, len(links))] {
		text += "\n" + short(l)
	}
	if n := len(links) - most; n > 0 {
		text += fmt.Sprintf("\nand %d more", n)
	}
	return text
}

// believable is the part of a converter's list of bodies that can be used.
func believable(claims []convert.Body) (bodies []convert.Body) {
	known := map[string]bool{}
	for _, b := range claims {
		if b.Name == "" || b.Name != short(b.Name) || known[b.Name] || !slices.Contains([]string{"body", "link", "solid"}, b.Kind) {
			continue
		}
		if len(bodies) == maxBodies {
			break
		}
		known[b.Name] = true
		b.Label = short(b.Label)
		bodies = append(bodies, b)
	}
	return bodies
}

// short leaves out what can't be printed, and all after maxName bytes.
func short(s string) string {
	var b strings.Builder
	for _, c := range s {
		if !unicode.IsPrint(c) {
			continue
		}
		if b.Len()+utf8.RuneLen(c) > maxName {
			break
		}
		b.WriteRune(c)
	}
	return b.String()
}

// pathless is an error without the path it is about, which does not belong in a log.
func pathless(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}
