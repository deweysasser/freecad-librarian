package web

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/deweysasser/freecad-librarian/internal/bambuddy"
	"github.com/deweysasser/freecad-librarian/internal/names"
	"github.com/deweysasser/freecad-librarian/internal/store"
)

// What is said here of Bambuddy 1.4.1 was tried with it. A 3MF as this server makes it can't be in its print queue, which
// takes sliced files only. Slicing makes another file. So a file with the content that was sent can be removed without
// harm to a print, and one with other content is not removed.

const (
	maxRemovals = 500
	sentLimit   = 45 * time.Second // to look up all that somebody has sent of a design
)

// removal is a file in Bambuddy that a person wants to be removed, as they saw it.
type removal struct {
	ID   int    `json:"id"`
	Seen string `json:"seen"`
}

// outcome is what became of a removal.
type outcome struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"` // why not
}

// removable tells whether a request to remove files makes sense.
func removable(all []removal, push bool) bool {
	seen := map[int]bool{}
	for _, r := range all {
		if r.ID < 1 || r.Seen == "" || seen[r.ID] {
			return false
		}
		seen[r.ID] = true
	}
	return len(all) == 0 || push && len(all) <= maxRemovals
}

// sentFile is a file that the person has sent, as it is in Bambuddy now.
type sentFile struct {
	ID         int       `json:"id"`
	Name       string    `json:"name"`
	SentAs     string    `json:"sent_as,omitempty"` // if it has another name now
	Version    string    `json:"version"`
	Order      string    `json:"order"` // "older", "same" or "newer" than the version that was asked about
	Time       time.Time `json:"time"`
	Size       int64     `json:"size"`
	Folder     int       `json:"folder,omitempty"`
	FolderName string    `json:"folder_name,omitempty"`
	Moved      bool      `json:"moved"`
	Problem    string    `json:"problem,omitempty"` // why it can't be removed from here
	Ticked     bool      `json:"ticked"`
	Seen       string    `json:"seen,omitempty"` // stands for all this; only if it can be removed
}

const (
	otherUser    = "It was sent with the key of another user of Bambuddy."
	otherContent = "Its content is not what was sent any more."
	isExternal   = "It is on an external disk, for which Bambuddy has no trash."
	notSent      = "You have not sent this file of this design from here."
	otherNow     = "It has changed in Bambuddy since you saw it."
	isNew        = "It is the file that was just sent."
)

// look compares a file with what was sent. It is bambuddy.ErrGone if it isn't there any more.
func (s *Server) look(ctx context.Context, key string, user bambuddy.User, was store.Sent) (sentFile, error) {
	_, version := names.Split(stemOf(was.File))
	f := sentFile{ID: was.ID, Name: was.Name, Version: version.Label, Time: was.Time, Size: was.Size, Folder: was.Folder}
	if was.User != nil && *was.User != user.ID {
		f.Problem = otherUser // and an ErrGone could mean that this user can't see it
		return f, nil
	}
	now, err := s.bambuddy.File(ctx, key, was.ID)
	if err != nil {
		return f, err
	}
	f.Name, f.Size, f.Folder, f.FolderName, f.Moved = now.Name, now.Size, now.Folder, now.FolderName, now.Folder != was.Folder
	if now.Name != was.Name {
		f.SentAs = was.Name
	}
	switch {
	case now.User != user.ID:
		f.Problem = otherUser
	case now.External:
		f.Problem = isExternal
	case now.SHA256 != was.SHA256 || now.Size != was.Size:
		f.Problem = otherContent
	case !user.CanDelete:
		f.Problem = bambuddy.ErrDelete.Error() + "."
	default:
		state, _ := json.Marshal([]any{"sent", was.Account, was.Server, was.ID, was.Design, now}) // these can't fail
		h := hmac.New(sha256.New, s.secret)
		_, _ = h.Write(state)
		f.Seen = hex.EncodeToString(h.Sum(nil)[:16])
	}
	return f, nil
}

func stemOf(file string) string { return strings.TrimSuffix(path.Base(file), path.Ext(file)) }

// listSent lists what the person has sent of a design that Bambuddy still has.
func (s *Server) listSent(w http.ResponseWriter, r *http.Request) {
	a := askOf(r)
	account := a.who.Account.ID
	if !s.asking.take(account) {
		w.Header().Set("Retry-After", "10")
		refuse(w, http.StatusTooManyRequests, "too_many", "Bambuddy is being asked for you already. Try again soon.")
		return
	}
	defer s.asking.free(account)
	ctx, cancel := context.WithTimeout(r.Context(), sentLimit)
	defer cancel()
	list, err := s.sentOf(ctx, account, *a.file)
	if err != nil {
		if errors.Is(err, bambuddy.ErrFailed) && r.Context().Err() == nil {
			s.log.Warn().Err(err).Str("account", account).Msg("Bambuddy did not tell of the files that were sent")
		}
		s.fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"sent": list})
}

func (s *Server) sentOf(ctx context.Context, account string, file store.File) ([]sentFile, error) {
	list := []sentFile{} // not nil, which would be null
	key, err := s.bambuddyKey(ctx, account)
	if err != nil {
		return nil, err
	}
	all, err := s.st.SentOf(ctx, account, s.bambuddy.Address(), file.Design)
	if err != nil || len(all) == 0 {
		return list, err
	}
	older, err := s.st.RemoveOlder(ctx, account)
	if err != nil {
		return nil, err
	}
	user, err := s.bambuddy.User(ctx, key)
	if err != nil {
		return nil, err
	}
	_, this := names.Split(stemOf(file.Path))
	for _, was := range all {
		f, err := s.look(ctx, key, user, was)
		if errors.Is(err, bambuddy.ErrGone) {
			if err := s.st.ForgetSent(ctx, account, was.Server, was.ID); err != nil {
				return nil, err
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		_, version := names.Split(stemOf(was.File))
		f.Order = [...]string{"older", "same", "newer"}[1+names.Compare(version, this)]
		f.Ticked = older && f.Order == "older" && f.Seen != "" && f.SentAs == "" && !f.Moved
		list = append(list, f)
	}
	return list, nil
}

// afterwards remembers a file that has arrived in Bambuddy, and then removes there what the person asked for.
// Whatever goes wrong here, the file was sent.
func (s *Server) afterwards(x *job, key string, id int, folder *int, remove []removal) (removed, kept []outcome) {
	server := s.bambuddy.Address()
	before, err := s.st.SentOf(s.life, x.account, server, x.exported.Design)
	known := map[int]store.Sent{}
	for _, was := range before {
		known[was.ID] = was
	}
	user, unknown := s.bambuddy.User(s.life, key)
	now := store.Sent{Account: x.account, Server: server, ID: id, Design: x.exported.Design, File: path.Base(x.exported.Path), Name: bambuddy.Accepted(x.Name),
		Size: x.Size, SHA256: x.sha256, Time: time.Now()}
	if folder != nil {
		now.Folder = *folder
	}
	if unknown == nil {
		now.User = &user.ID
	}
	if err := s.st.AddSent(s.life, now); err != nil {
		s.log.Error().Err(err).Str("account", x.account).Msg("A file that was sent to Bambuddy is not remembered")
	}
	if len(remove) == 0 {
		return nil, nil
	}
	s.jobs.change(x, func() { x.State = removing })
	stop := cmp.Or(err, unknown) // why nothing more is tried
	for _, r := range remove {
		was, ok := known[r.ID]
		o := outcome{ID: r.ID, Name: was.Name}
		switch {
		case r.ID == id: // Bambuddy uses the ID of a file again that it has forgotten
			o.Reason = isNew
		case stop != nil:
			o.Reason = s.why(x, stop)
		case !ok:
			o.Reason = notSent
		default:
			var gone bool
			gone, o.Reason, stop = s.remove(x, key, user, was, r.Seen)
			if gone {
				continue
			}
		}
		if o.Reason == "" {
			removed = append(removed, o)
		} else {
			kept = append(kept, o)
		}
	}
	return removed, kept
}

// remove moves one file to Bambuddy's trash, if it is still as the person saw it. It tells whether it was gone before, or
// the reason why it is still there, and stop if there is no use in trying others.
func (s *Server) remove(x *job, key string, user bambuddy.User, was store.Sent, seen string) (gone bool, reason string, stop error) {
	f, err := s.look(s.life, key, user, was)
	var trashed bool
	switch {
	case err != nil:
	case f.Problem != "":
		return false, f.Problem, nil
	case !hmac.Equal([]byte(f.Seen), []byte(seen)):
		return false, otherNow, nil
	default:
		trashed, err = s.bambuddy.Remove(s.life, key, was.ID)
		if bambuddy.Unclear(err) {
			s.why(x, err)
			return false, "It is not known whether it is in the trash now: " + strings.TrimPrefix(err.Error(), bambuddy.ErrFailed.Error()+": ") + ".", err
		}
	}
	gone = errors.Is(err, bambuddy.ErrGone)
	if err != nil && !gone {
		return false, s.why(x, err), err
	}
	if err := s.st.ForgetSent(s.life, x.account, was.Server, was.ID); err != nil {
		s.log.Error().Err(err).Str("account", x.account).Msg("A file that was removed from Bambuddy is not forgotten")
	}
	if !gone && !trashed {
		return false, "Bambuddy has removed it without its trash, as it had just become an external file.", nil
	}
	return gone, "", nil
}

// why is an error in words for the person, and in the log.
func (s *Server) why(x *job, err error) string {
	s.log.Warn().Err(pathless(err)).Str("account", x.account).Msg("A file was not removed from Bambuddy")
	for _, known := range []error{bambuddy.ErrKey, bambuddy.ErrRights, bambuddy.ErrRead, bambuddy.ErrDelete, bambuddy.ErrFailed} {
		if errors.Is(err, known) {
			return err.Error() + "."
		}
	}
	return wentWrong
}

// removeOlder saves whether older versions are ticked for removal at first.
func (s *Server) removeOlder(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var err error
		if on {
			err = s.bambuddyOff()
		}
		if err == nil {
			err = s.st.SetRemoveOlder(r.Context(), askOf(r).who.Account.ID, on)
		}
		if err != nil {
			s.fail(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
