package web

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/fcstd"
	"github.com/deweysasser/freecad-librarian/internal/library"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// download sends a file, if it still has the content that the index knows. The person may see
// that content, and not whatever has taken its place since.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	owner, err := s.st.Account(r.Context(), a.file.Account)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	f, err := s.lib.Open(owner, a.file.Path)
	if err == nil {
		defer f.Close()
		var content io.ReadSeeker
		if content, err = verified(f, a.file.SHA256); err == nil {
			attach(w, r, content, path.Base(a.file.Path), a.file.SHA256)
			return
		}
	}
	if !errors.Is(err, errChanged) && !errors.Is(err, fs.ErrNotExist) {
		s.log.Warn().Str("account", owner.ID).Str("file", a.file.ID).Msg("A file can't be read for a download")
	}
	if !a.mine {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	refuse(w, http.StatusConflict, "changed", "The file has just changed or can't be read. The list follows shortly.")
}

var errChanged = errors.New("the file has changed")

// verifiedFile stops when somebody writes into the file while it is sent.
type verifiedFile struct {
	f   *os.File
	was fs.FileInfo
}

// verified checks the content of an open file, and gives it from the start.
func verified(f *os.File, want string) (io.ReadSeeker, error) {
	was, err := f.Stat()
	if err != nil {
		return nil, err
	}
	v := &verifiedFile{f, was}
	if _, err := v.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	sha, err := hashOf(v)
	if err != nil {
		return nil, err
	}
	if sha != want {
		return nil, errChanged
	}
	return v, nil
}

// hashOf reads all of f, and goes back to the start.
func hashOf(f io.ReadSeeker) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", err
	}
	_, err := f.Seek(0, io.SeekStart)
	return hex.EncodeToString(hash.Sum(nil)), err
}

func (v *verifiedFile) Seek(offset int64, whence int) (int64, error) { return v.f.Seek(offset, whence) }

func (v *verifiedFile) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	// After reading, so that what was read is surely from before any change.
	if is, statErr := v.f.Stat(); statErr != nil || is.Size() != v.was.Size() || !is.ModTime().Equal(v.was.ModTime()) || changed(is) != changed(v.was) {
		return 0, errChanged
	}
	return n, err
}

// changed is when the file or what is said of it changed. Unlike the other time, no program can set it.
func changed(info fs.FileInfo) syscall.Timespec { return info.Sys().(*syscall.Stat_t).Ctim }

// limited lets a person have only a few downloads at once, as each reads the whole file first.
func (s *Server) limited(download http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		account := askOf(r).who.Account.ID
		if !s.downloads.take(account) {
			w.Header().Set("Retry-After", "10")
			refuse(w, http.StatusTooManyRequests, "too_many", "You are downloading several files already. Try again when one is done.")
			return
		}
		defer s.downloads.free(account)
		download(w, r)
	}
}

// attach sends a file to be saved, never to be shown by the browser.
func attach(w http.ResponseWriter, r *http.Request, content io.ReadSeeker, name, sha string) {
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": strings.ToValidUTF8(name, "_")}))
	send(w, r, content, sha)
}

// send answers with content, or that the asker has it already.
func send(w http.ResponseWriter, r *http.Request, content io.ReadSeeker, sha string) {
	w.Header().Set("ETag", `"`+sha+`"`)
	w.Header().Set("Cache-Control", "private, no-cache")
	r.Header.Del("Range") // the whole file has been read for this, and many small parts would cost too much
	http.ServeContent(w, r, "", time.Time{}, content)
}

func (s *Server) mesh(w http.ResponseWriter, r *http.Request) {
	f, err := s.queue.Mesh(*askOf(r).file)
	s.preview(w, r, f, err, "application/octet-stream", "gzip")
}

func (s *Server) thumbnail(w http.ResponseWriter, r *http.Request) {
	f, err := s.queue.Thumbnail(*askOf(r).file)
	s.preview(w, r, f, err, "image/png", "")
}

// preview sends a result of the converter. It changes with the files that the design links to, so
// its ETag is its own hash.
func (s *Server) preview(w http.ResponseWriter, r *http.Request, f io.ReadSeekCloser, err error, kind, encoding string) {
	var sha string
	if err == nil {
		defer f.Close()
		sha, err = hashOf(f)
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	w.Header().Set("Content-Type", kind)
	if encoding != "" {
		w.Header().Set("Content-Encoding", encoding)
	}
	send(w, r, f, sha)
}

func (s *Server) retry(w http.ResponseWriter, r *http.Request) {
	s.queue.Retry(*askOf(r).file)
	w.WriteHeader(http.StatusNoContent)
}

var quotedSHA = regexp.MustCompile(`^"([0-9a-f]{64})"$`)

// conditionOf reads what an upload may do when the path is taken.
func conditionOf(r *http.Request) (c library.Condition, err error) {
	switch r.URL.Query().Get("as") {
	case "":
	case "next-version":
		c.NextVersion = true
	default:
		return c, store.ErrBadQuery
	}
	if match, ok := r.Header["If-Match"]; ok {
		m := quotedSHA.FindStringSubmatch(strings.Join(match, ","))
		// "*" would replace whatever is there, unseen.
		if m == nil || c.NextVersion {
			return c, store.ErrBadQuery
		}
		c.IfMatch = m[1]
	}
	return c, nil
}

// inTheWay gives the answer for an upload that was refused because of the file at its path, or else 0.
func inTheWay(err error) (status int, code string) {
	switch {
	case errors.Is(err, library.ErrExists):
		return http.StatusConflict, "exists"
	case errors.Is(err, library.ErrChanged):
		return http.StatusPreconditionFailed, "changed"
	}
	return 0, ""
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	account := askOf(r).who.Account
	c, err := conditionOf(r)
	if err == nil && r.ContentLength > fcstd.MaxFile {
		err = library.ErrTooLarge
	}
	if err == nil && !s.uploads.take(account.ID) {
		drain(r)
		w.Header().Set("Retry-After", "10")
		refuse(w, http.StatusTooManyRequests, "too_many", "You are uploading several files already. Try again when one is done.")
		return
	}
	var saved, sha string
	if err == nil {
		defer s.uploads.free(account.ID)
		saved, sha, err = s.lib.Upload(r.Context(), account, r.URL.Query().Get("path"), r.Body, c)
	}
	if err != nil {
		if !errors.Is(err, library.ErrTooLarge) {
			drain(r)
		}
		if status, code := inTheWay(err); status != 0 {
			if there, unknown := s.lib.Taken(r.Context(), account, r.URL.Query().Get("path")); unknown == nil {
				reply(w, status, map[string]any{"error": code, "message": err.Error(), "there": map[string]any{
					"path": there.Path, "sha256": there.SHA256, "size": there.Size, "modified": there.ModTime}})
				return
			} // else it is no ordinary file, or has just gone
		}
		s.fail(w, r, err)
		return
	}
	status := http.StatusCreated
	if c.IfMatch != "" {
		status = http.StatusOK
	}
	w.Header().Set("ETag", `"`+sha+`"`)
	reply(w, status, map[string]string{"path": saved, "sha256": sha})
}

// drain takes the rest of an upload that is refused, because browsers don't read an answer that
// comes before they have sent everything. Who waits to be asked for the body does.
func drain(r *http.Request) {
	if r.Header.Get("Expect") == "" {
		_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, fcstd.MaxFile))
	}
}
