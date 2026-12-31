package web

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed" // for openapi.yaml
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/convert"
	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/store"
	"github.com/deweysasser/freecad-librarian/internal/work"
)

//go:embed openapi.yaml
var document []byte

func (s *Server) openapi(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml")
	_, _ = w.Write(document)
}

// text gives a document as plain text, which every browser shows instead of saving it.
func text(content []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(content)
	}
}

// health tells whether the database answers. That nothing can be converted is only told: a new
// start would not change it, and the rest works.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if _, err := s.st.File(r.Context(), store.Viewer{}, ""); !errors.Is(err, store.ErrNotFound) {
		refuse(w, http.StatusServiceUnavailable, "no_database", "The database does not answer.")
		return
	}
	reply(w, http.StatusOK, map[string]string{"status": "ok", "problem": s.queue.Problem()})
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	who := askOf(r).who
	reply(w, http.StatusOK, map[string]any{
		"name": who.Account.Name, "folder": who.Account.Dir, "read_only": who.Account.ReadOnly,
		"local": who.Local, "token": who.Token, "write": who.Write,
		"problem": s.lib.Problem(who.Account.ID), "server_problem": s.queue.Problem(),
		"max_upload": fcstd.MaxFile,
	})
}

// file is a store.File as the API shows it.
type file struct {
	ID       string    `json:"id"`
	Design   string    `json:"design"`
	Path     string    `json:"path"`
	Kind     string    `json:"kind"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
	SHA256   string    `json:"sha256"`
	Version  string    `json:"version,omitempty"`
	Current  bool      `json:"current,omitempty"`
	From     string    `json:"from,omitempty"`
	// When its owner deleted it. It stays in the folder for 30 days from then, and only its owner sees it.
	Deleted *time.Time `json:"deleted,omitempty"`

	// For the owner only, and only within a design.
	Shared    *bool `json:"shared,omitempty"`
	Shareable *bool `json:"shareable,omitempty"`
	// Why others don't see this version of a public design, if that is for what it links to, or an export or note,
	// if that is for a version that they don't see.
	Hidden string `json:"hidden,omitempty"`

	Conversion *conversion `json:"conversion,omitempty"` // of a version
}

type conversion struct {
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
	// Another one for each new preview, as the file can stay the same while a part it links to changes.
	Preview string         `json:"preview,omitempty"`
	Detail  string         `json:"detail,omitempty"` // for the owner only
	Bodies  []convert.Body `json:"bodies,omitempty"`
}

func (s *Server) file(f store.File, mine bool) file {
	out := file{ID: f.ID, Design: f.Design, Path: f.Path, Kind: f.Kind, Size: f.Size, Modified: f.ModTime, SHA256: f.SHA256,
		Version: f.Version, Current: f.Current, From: f.From, Shared: f.Shared, Shareable: f.Shareable}
	if mine {
		out.Hidden = whyHidden(f)
	}
	if !f.Deleted.IsZero() {
		out.Deleted = &f.Deleted
	}
	if f.Kind == store.KindDesign {
		state := s.queue.State(f)
		out.Conversion = &conversion{Status: state.Status, Reason: state.Reason, Bodies: state.Bodies}
		if state.Status == work.Ready {
			out.Conversion.Preview = s.previewID(f)
		}
		if mine {
			out.Conversion.Detail = state.Detail
		} else {
			out.Conversion.Bodies = bodiesForOthers(state.Bodies)
		}
	}
	return out
}

// whyHidden tells the owner of links that they have not agreed to share, or that an export or note is held back.
func whyHidden(f store.File) string {
	if f.Withheld {
		return "Others don't see it, as this design has or had a version that they don't see, and this was not in the list that you agreed to share."
	}
	links := f.Unagreed
	if len(links) == 0 {
		return ""
	}
	const most = 5
	var names []string
	for _, l := range links {
		if !fcstd.IsPath(l) {
			return "Others don't see it, as it can't be told what it links to."
		}
		names = append(names, strconv.Quote(l))
	}
	more := ""
	if len(names) > most {
		more = fmt.Sprintf(" and %d more", len(names)-most)
		names = names[:most]
	}
	return "Others don't see it, as it links to files that you have not agreed to share: " + strings.Join(names, ", ") + more + "."
}

// previewID tells one preview of a file from the next. It comes only from the size of the converter's result
// and when that was saved, so it can't be checked against a guess of what is in a private part.
func (s *Server) previewID(f store.File) string {
	mesh, err := s.queue.Mesh(f)
	if err != nil {
		return ""
	}
	defer mesh.Close()
	file, ok := mesh.(fs.File)
	if !ok {
		return ""
	}
	info, err := file.Stat()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(fmt.Append(nil, info.ModTime().UnixNano(), " ", info.Size()))
	return hex.EncodeToString(sum[:8])
}

// bodiesForOthers leaves out what links are called, as FreeCAD names them after the parts that they
// lead to, which may be private. Instead they have their place in the list, from 1. FreeCAD has no
// names with a "#". Whoever gets such a name back finds the body at the same place in the queue's list.
func bodiesForOthers(bodies []convert.Body) []convert.Body {
	bodies = slices.Clone(bodies)
	for i := range bodies {
		if b := &bodies[i]; b.Kind == "link" {
			b.Name, b.Label = fmt.Sprintf("#%d", i+1), ""
		}
	}
	return bodies
}

func (s *Server) files(list []store.File, mine bool) []file {
	out := make([]file, len(list)) // and not nil, which would be null
	for i, f := range list {
		out[i] = s.file(f, mine)
	}
	return out
}

// card is a design in a list.
type card struct {
	ID     string   `json:"id"`
	Owner  string   `json:"owner"`
	Mine   bool     `json:"mine"`
	Folder string   `json:"folder"`
	Name   string   `json:"name"`
	Tags   []string `json:"tags"`
	// The folders its versions are in, and those around them: groups like tags, which nobody sets.
	Folders  []string  `json:"folders"`
	Modified time.Time `json:"modified"`
	Stale    bool      `json:"stale"`
	Deleted  bool      `json:"deleted,omitempty"` // by its owner: all its versions are
	Current  file      `json:"current"`
}

func (s *Server) card(c store.Card) card {
	return card{c.ID, c.Owner, c.Mine, c.Folder, c.Name, some(c.Tags), some(c.Folders), c.Modified, c.Stale, c.Deleted, s.file(c.Current, c.Mine)}
}

// some is never nil, which would be null in JSON.
func some[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

type fullDesign struct {
	card
	Versions     []file   `json:"versions"`
	Exports      []file   `json:"exports"`
	LooseExports []file   `json:"loose_exports"`
	Notes        []file   `json:"notes"`
	Conflicts    []file   `json:"conflicts,omitempty"`
	OldTags      []string `json:"old_tags,omitempty"`
}

func (s *Server) fullDesign(d store.Design) fullDesign {
	return fullDesign{s.card(d.Card), s.files(d.Versions, d.Mine), s.files(d.Exports, d.Mine), s.files(d.LooseExports, d.Mine),
		s.files(d.Notes, d.Mine), s.files(d.Conflicts, d.Mine), d.OldTags}
}

func (s *Server) design(w http.ResponseWriter, r *http.Request) {
	reply(w, http.StatusOK, s.fullDesign(*askOf(r).design))
}

// scopeOf reads "mine", "shared", or both.
func scopeOf(r *http.Request) (string, error) {
	switch scope := r.URL.Query().Get("scope"); scope {
	case "", store.ScopeMine, store.ScopeShared:
		return scope, nil
	case store.ScopeMine + "," + store.ScopeShared, store.ScopeShared + "," + store.ScopeMine:
		return "", nil
	}
	return "", store.ErrBadQuery
}

const mostListed = 500

// limitOf is how many a page of a list should have at most.
func limitOf(r *http.Request) (int, error) {
	text := r.URL.Query().Get("limit")
	if text == "" {
		return 100, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 || n > mostListed {
		return 0, store.ErrBadQuery
	}
	return n, nil
}

func (s *Server) designs(w http.ResponseWriter, r *http.Request) {
	scope, err := scopeOf(r)
	limit, err2 := limitOf(r)
	if err != nil || err2 != nil {
		s.fail(w, r, store.ErrBadQuery)
		return
	}
	q := r.URL.Query()
	page, err := s.st.Search(r.Context(), askOf(r).viewer(), store.Query{Words: strings.Fields(q.Get("q")), Tags: q["tag"],
		Folder: q.Get("folder"), Scope: scope, Sort: q.Get("sort"), Cursor: q.Get("cursor"), Limit: limit})
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type counted struct {
		card
		Versions int `json:"versions"`
		Exports  int `json:"exports"`
	}
	list := make([]counted, len(page.Designs))
	for i, c := range page.Designs {
		list[i] = counted{s.card(c), c.Versions, c.Exports}
	}
	reply(w, http.StatusOK, map[string]any{"designs": list, "total": page.Total, "next": page.Next})
}

// paged answers with the part of a list that a request asks for. key gives each item its place: it
// is never empty, nor the same for two. The cursor shows it, so it must not be a secret.
func paged[T any](s *Server, w http.ResponseWriter, r *http.Request, name string, list []T, key func(T) string) {
	limit, err := limitOf(r)
	after, err2 := base64.RawURLEncoding.DecodeString(r.URL.Query().Get("cursor"))
	if err != nil || err2 != nil {
		s.fail(w, r, store.ErrBadQuery)
		return
	}
	slices.SortFunc(list, func(a, b T) int { return cmp.Compare(key(a), key(b)) })
	list = slices.DeleteFunc(list, func(x T) bool { return key(x) <= string(after) })
	next := ""
	if len(list) > limit {
		list = list[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(key(list[limit-1])))
	}
	reply(w, http.StatusOK, map[string]any{name: some(list), "next": next})
}

// newestFirst is a key for paged.
func newestFirst(t time.Time, id string) string {
	return fmt.Sprintf("%019d %s", math.MaxInt64-t.UnixNano(), id)
}

func (s *Server) tags(w http.ResponseWriter, r *http.Request) {
	var counts []store.TagCount
	scope, err := scopeOf(r)
	if err == nil {
		counts, err = s.st.Tags(r.Context(), askOf(r).viewer(), scope)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type tag struct {
		Tag   string `json:"tag"` // "" for designs without any
		Count int    `json:"count"`
	}
	var list []tag
	for _, c := range counts {
		list = append(list, tag(c))
	}
	paged(s, w, r, "tags", list, func(t tag) string { return "#" + t.Tag })
}

func (s *Server) folders(w http.ResponseWriter, r *http.Request) {
	var counts []store.FolderCount
	scope, err := scopeOf(r)
	if err == nil {
		counts, err = s.st.Folders(r.Context(), askOf(r).viewer(), scope)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type folder struct {
		Folder string `json:"folder"`
		Count  int    `json:"count"`
	}
	var list []folder
	for _, c := range counts {
		list = append(list, folder(c))
	}
	paged(s, w, r, "folders", list, func(f folder) string { return f.Folder })
}

// exportTags gives all tags of a person's own designs, so that they can take them elsewhere.
func (s *Server) exportTags(w http.ResponseWriter, r *http.Request) {
	type tagged struct {
		Folder string   `json:"folder"`
		Name   string   `json:"name"`
		Tags   []string `json:"tags"`
	}
	list := []tagged{}
	for q := (store.Query{Scope: store.ScopeMine, Sort: store.SortName, Limit: mostListed}); ; {
		page, err := s.st.Search(r.Context(), askOf(r).viewer(), q)
		if err != nil {
			s.fail(w, r, err)
			return
		}
		for _, c := range page.Designs {
			if len(c.Tags) > 0 {
				list = append(list, tagged{c.Folder, c.Name, c.Tags})
			}
		}
		if q.Cursor = page.Next; q.Cursor == "" {
			break
		}
	}
	w.Header().Set("Content-Disposition", `attachment; filename="tags.json"`)
	reply(w, http.StatusOK, map[string]any{"designs": list})
}

// sharing is what others see of a design, or would see if its owner added "public" now. It is for
// the owner only.
type sharing struct {
	Public bool         `json:"public"`
	Files  []sharedFile `json:"files"`
	// False if Linked and Missing may lack something, as the links of a file can't be read or are too many.
	Complete bool `json:"complete"`

	listed []store.File // the same as Files
}

// sharedFile is a file that others can see and download. For a version it has the paths of the files
// that it links to, however indirectly. Others see those as parts of its preview and in a 3MF, and if
// somebody else made the design, code in it could give the files away. Adding "public" agrees to that. It
// covers the files that turn up later at the missing ones, but no other links.
type sharedFile struct {
	file
	Linked  []string `json:"linked,omitempty"`
	Missing []string `json:"missing,omitempty"`
}

func (s *Server) sharingOf(ctx context.Context, d store.Design) (sharing, error) {
	out := sharing{Public: slices.Contains(d.Tags, store.Public), Files: []sharedFile{}, Complete: true}
	entries, err := s.st.Entries(ctx, d.Current.Account)
	if err != nil {
		return out, err
	}
	there := map[string]bool{}
	for _, e := range entries {
		there[e.Path] = true
	}
	for _, f := range slices.Concat(d.Versions, d.Exports, d.LooseExports, d.Notes) {
		if f.Shareable == nil || !*f.Shareable {
			continue
		}
		shared := sharedFile{file: s.file(f, true)}
		for _, l := range f.Links {
			switch {
			case !fcstd.IsPath(l):
				out.Complete = false
			case there[l]:
				shared.Linked = append(shared.Linked, l)
			default:
				shared.Missing = append(shared.Missing, l)
			}
		}
		out.Files = append(out.Files, shared)
		out.listed = append(out.listed, f)
	}
	return out, nil
}

func (s *Server) sharing(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	out, err := s.sharingOf(r.Context(), *a.design)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("ETag", `"`+out.etag()+`"`)
	reply(w, http.StatusOK, out)
}

// etag stands for all that others see, or would see. How far the previews are does not matter.
func (l sharing) etag() string {
	type item struct {
		ID, Path, SHA256 string
		Linked, Missing  []string
	}
	items := make([]item, len(l.Files))
	for i, f := range l.Files {
		items[i] = item{f.ID, f.Path, f.SHA256, f.Linked, f.Missing}
	}
	hash := sha256.New()
	_ = json.NewEncoder(hash).Encode([]any{items, l.Complete}) // a hash takes everything
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *Server) addTag(w http.ResponseWriter, r *http.Request)    { s.changeTag(w, r, s.st.AddTag) }
func (s *Server) removeTag(w http.ResponseWriter, r *http.Request) { s.changeTag(w, r, s.st.RemoveTag) }

func (s *Server) changeTag(w http.ResponseWriter, r *http.Request, change func(ctx context.Context, account, design, tag string) error) {
	a := askOf(r)
	tag, err := store.NormalTag(r.PathValue("tag"))
	share := tag == store.Public && r.Method == http.MethodPut
	var list sharing
	match, conditional := r.Header["If-Match"]
	if err == nil && conditional && (!share || !quotedSHA.MatchString(strings.Join(match, ","))) {
		err = store.ErrBadQuery
	}
	if err == nil && share {
		// First, as nothing may be shared unless its owner is told what that is.
		list, err = s.sharingOf(r.Context(), *a.design)
	}
	if err == nil && conditional {
		change = func(ctx context.Context, account, design, _ string) error {
			if match[0] != `"`+list.etag()+`"` {
				return store.ErrOutOfDate
			}
			return s.st.Publish(ctx, account, design, list.listed) // it looks again as it publishes
		}
	}
	if err == nil {
		err = change(r.Context(), a.who.Account.ID, a.design.ID, tag)
	}
	if errors.Is(err, store.ErrOutOfDate) {
		refuse(w, http.StatusPreconditionFailed, "changed", "What others would see has just changed, so nothing was shared.")
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.queue.Note(a.who.Account.ID)

	// It has happened, so nothing may turn the answer into an error. What can't be read again is as it
	// was before, but for this change.
	tags := slices.DeleteFunc(slices.Clone(a.design.Tags), func(t string) bool { return t == tag })
	if r.Method == http.MethodPut {
		tags = append(tags, tag)
		slices.Sort(tags)
	}
	list.Public = true
	if d, err := s.st.Design(r.Context(), a.viewer(), a.design.ID); err == nil {
		tags = d.Tags
		if share {
			if now, err := s.sharingOf(r.Context(), d); err == nil {
				list = now
			}
		}
	}
	out := map[string]any{"tags": some(tags)}
	if share {
		out["sharing"] = list
	}
	reply(w, http.StatusOK, out)
}

func (s *Server) tokens(w http.ResponseWriter, r *http.Request) {
	have, err := s.st.Tokens(r.Context(), askOf(r).who.Account.ID)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type token struct {
		ID      string    `json:"id"`
		Name    string    `json:"name"`
		Write   bool      `json:"write"`
		Created time.Time `json:"created"`
		Expires time.Time `json:"expires,omitzero"`
		Used    time.Time `json:"used,omitzero"`
	}
	var list []token
	for _, t := range have {
		list = append(list, token{t.ID, t.Name, t.Write, t.Created, t.Expires, t.Used})
	}
	paged(s, w, r, "tokens", list, func(t token) string { return newestFirst(t.Created, t.ID) })
}

func (s *Server) newToken(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name    string    `json:"name"`
		Write   bool      `json:"write"`
		Expires time.Time `json:"expires"`
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	err := d.Decode(&in)
	if err == nil {
		if _, err = d.Token(); errors.Is(err, io.EOF) {
			err = nil
		} else if err == nil {
			err = store.ErrBadQuery // there is more after the object
		}
	}
	if err != nil {
		var large *http.MaxBytesError
		if !errors.As(err, &large) && !errors.Is(err, errIncomplete) {
			err = store.ErrBadQuery
		}
		s.fail(w, r, err)
		return
	}
	secret, err := s.auth.NewToken(r.Context(), askOf(r).who.Account.ID, in.Name, in.Write, in.Expires)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"token": secret})
}

func (s *Server) deleteToken(w http.ResponseWriter, r *http.Request) {
	if err := s.st.DeleteToken(r.Context(), askOf(r).who.Account.ID, r.PathValue("id")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) replaced(w http.ResponseWriter, r *http.Request) {
	have, err := s.lib.Replaced(askOf(r).who.Account)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	type replaced struct {
		ID     string    `json:"id"`
		Path   string    `json:"path"`
		SHA256 string    `json:"sha256"`
		Size   int64     `json:"size"`
		Time   time.Time `json:"time"`
	}
	var list []replaced
	for _, f := range have {
		list = append(list, replaced(f))
	}
	paged(s, w, r, "files", list, func(f replaced) string { return newestFirst(f.Time, f.ID) })
}

func (s *Server) downloadReplaced(w http.ResponseWriter, r *http.Request) {
	f, info, err := s.lib.OpenReplaced(askOf(r).who.Account, r.PathValue("id"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer f.Close()
	attach(w, r, f, path.Base(info.Path), info.SHA256)
}
