package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"slices"

	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// folderOf reads the folder that a move is to go to.
func folderOf(r *http.Request) (string, error) {
	var in struct {
		Folder *string `json:"folder"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Folder == nil || *in.Folder == "" {
		return "", store.ErrBadQuery
	}
	return *in.Folder, nil
}

// left is a file that a move of several has not taken.
type left struct {
	Path    string `json:"path"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

// whyLeft gives the code and the text for a file that was left.
func (s *Server) whyLeft(r *http.Request, f store.File, err error) left {
	for _, known := range refusals {
		if errors.Is(err, known.err) {
			return left{f.Path, known.code, err.Error()}
		}
	}
	if r.Context().Err() == nil {
		s.log.Error().Err(pathless(err)).Str("route", r.Pattern).Msg("A file could not be moved")
	}
	return left{f.Path, "internal", wentWrong}
}

// filesOf is all files of a design, the versions last, so that a move leaves the design what it is while its other
// files go.
func filesOf(d store.Design) []store.File {
	var all []store.File
	for _, list := range [][]store.File{d.Exports, d.Notes, d.Conflicts, d.Versions} {
		all = append(all, list...)
	}
	// An export that only its name puts with the design may be of something else, unless it is beside a version.
	var beside []store.File
	for _, f := range d.LooseExports {
		if slices.ContainsFunc(d.Versions, func(v store.File) bool { return path.Dir(v.Path) == path.Dir(f.Path) }) {
			beside = append(beside, f)
		}
	}
	return append(beside, all...)
}

func (s *Server) moveFile(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	to, err := folderOf(r)
	var moved string
	if err == nil {
		moved, err = s.move(r, *a.file, to)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"path": moved})
}

// mark deletes files, or restores them: they stay in the folder, and the mark decides who sees them.
func (s *Server) mark(w http.ResponseWriter, r *http.Request, files []store.File, change func(context.Context, string, []string) error) {
	account := askOf(r).who.Account
	if account.ReadOnly {
		s.fail(w, r, library.ErrReadOnly)
		return
	}
	ids := make([]string, len(files))
	for i, f := range files {
		ids[i] = f.ID
	}
	if err := change(r.Context(), account.ID, ids); err != nil {
		s.fail(w, r, err)
		return
	}
	s.queue.Note(account.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) deleteFile(w http.ResponseWriter, r *http.Request) {
	s.mark(w, r, []store.File{*askOf(r).file}, s.st.MarkFiles)
}

func (s *Server) restoreFile(w http.ResponseWriter, r *http.Request) {
	s.mark(w, r, []store.File{*askOf(r).file}, s.st.UnmarkFiles)
}

func (s *Server) deleteDesign(w http.ResponseWriter, r *http.Request) {
	s.mark(w, r, filesOf(*askOf(r).design), s.st.MarkFiles)
}

func (s *Server) restoreDesign(w http.ResponseWriter, r *http.Request) {
	s.mark(w, r, filesOf(*askOf(r).design), s.st.UnmarkFiles)
}

// each does something to every file of a design, and tells which were done and which were left.
func (s *Server) each(w http.ResponseWriter, r *http.Request, do func(store.File) (string, error)) {
	done, not := []string{}, []left{}
	for _, f := range filesOf(*askOf(r).design) {
		p, err := do(f)
		if err != nil {
			not = append(not, s.whyLeft(r, f, err))
			continue
		}
		done = append(done, p)
	}
	reply(w, http.StatusOK, map[string]any{"done": done, "left": not})
}

func (s *Server) moveDesign(w http.ResponseWriter, r *http.Request) {
	to, err := folderOf(r)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.each(w, r, func(f store.File) (string, error) { return s.move(r, f, to) })
}

// move moves a file of the asker's own. What is deleted stays so, as that is known by its content.
func (s *Server) move(r *http.Request, f store.File, to string) (string, error) {
	return s.lib.Move(r.Context(), askOf(r).who.Account, f.Path, to)
}
