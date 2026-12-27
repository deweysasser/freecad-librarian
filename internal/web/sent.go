package web

import (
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
	grace       = 3 * time.Second  // to write down what Bambuddy has done, once the server is to stop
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
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"` // why it is not in the trash
}

// What can become of a removal.
const (
	trashed = "trashed"
	deleted = "deleted" // for good
	unknown = "unknown" // if it is still there
	kept    = "kept"
)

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
	outOfDate    = "The list is out of date. Load it again."
	notConfirmed = "It could not be confirmed that the new file has arrived."
)

var errForGood = errors.New("Bambuddy has just removed a file for good, so nothing more was tried")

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
		f.Seen = s.thisRun() + s.sign("sent", was.Account, was.Server, was.ID, was.Design, now)
	}
	return f, nil
}

func (s *Server) sign(all ...any) string {
	b, _ := json.Marshal(all) // these can't fail
	h := hmac.New(sha256.New, s.secret)
	_, _ = h.Write(b)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// thisRun begins each sentFile.Seen, and is another one after each start of the server, as the secret is.
func (s *Server) thisRun() string { return s.sign("run")[:8] + "." }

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
		// Without a version it can be the current file, for all that its name tells.
		f.Ticked = older && f.Order == "older" && f.Version != "" && f.Seen != "" && f.SentAs == "" && !f.Moved
		list = append(list, f)
	}
	return list, nil
}

// outlast is a context that goes on for a while after another has ended.
func outlast(life context.Context, by time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(life))
	stop := context.AfterFunc(life, func() {
		select {
		case <-time.After(by):
			cancel()
		case <-ctx.Done():
		}
	})
	return ctx, func() { stop(); cancel() }
}

// confirm looks whether Bambuddy has the file that it has just given an ID, as any 2xx could say so. If not, or if that
// can't be found out, it gives the reason.
func (s *Server) confirm(ctx context.Context, x *job, key string, id int) (user bambuddy.User, reason string) {
	const message = "It could not be confirmed that Bambuddy has a file"
	user, err := s.bambuddy.User(ctx, key)
	if err != nil {
		return user, s.why(x, err, message)
	}
	f, err := s.bambuddy.File(ctx, key, id)
	before := false
	if err == nil {
		before, err = s.st.HasSent(ctx, store.Sent{Account: x.account, Server: s.bambuddy.Address(), ID: id, Size: x.Size, SHA256: x.sha256})
	}
	switch {
	case before: // it has the right content, but is not the new one
		reason = "Bambuddy names a file that you had sent before."
	case errors.Is(err, bambuddy.ErrGone):
		reason = "Bambuddy has no such file."
	case err != nil:
		return user, s.why(x, err, message)
	case f.Size != x.Size || f.SHA256 != x.sha256:
		reason = "The file that Bambuddy names has other content."
	case f.User != user.ID:
		reason = "The file that Bambuddy names belongs to another user there."
	case f.External:
		reason = "Bambuddy has put it on an external disk, and such files are not checked here."
	default:
		return user, ""
	}
	s.log.Warn().Str("account", x.account).Str("reason", reason).Msg(message)
	return user, reason
}

// afterwards remembers a file that Bambuddy says has arrived, and then removes there what the person asked for. If it
// can't be confirmed that the file is there, it does neither and gives the reason. The file counts as sent in any case.
func (s *Server) afterwards(x *job, key string, id int, folder *int, remove []removal) (unconfirmed string, removals []outcome) {
	ctx, cancel := outlast(s.life, grace)
	defer cancel()
	server := s.bambuddy.Address()
	before, stop := s.st.SentOf(ctx, x.account, server, x.exported.Design) // stop is why nothing more is tried
	known := map[int]store.Sent{}
	for _, was := range before {
		known[was.ID] = was
	}
	user, unconfirmed := s.confirm(ctx, x, key, id)
	if unconfirmed != "" {
		for _, r := range remove {
			removals = append(removals, outcome{ID: r.ID, Name: known[r.ID].Name, State: kept, Reason: notConfirmed})
		}
		return unconfirmed, removals
	}
	now := store.Sent{Account: x.account, Server: server, ID: id, Design: x.exported.Design, File: path.Base(x.exported.Path), Name: bambuddy.Accepted(x.Name),
		Size: x.Size, SHA256: x.sha256, User: &user.ID, Time: time.Now()}
	if folder != nil {
		now.Folder = *folder
	}
	if err := s.st.AddSent(ctx, now); err != nil {
		s.log.Error().Err(err).Str("account", x.account).Msg("A file that was sent to Bambuddy is not remembered")
	}
	if len(remove) == 0 {
		return "", nil
	}
	s.jobs.change(x, func() { x.State = removing })
	for _, r := range remove {
		was, ok := known[r.ID]
		o, gone := outcome{ID: r.ID, Name: was.Name, State: kept}, false
		switch {
		case r.ID == id: // Bambuddy uses the ID of a file again that it has forgotten
			o.Reason = isNew
		case stop != nil:
			o.Reason = s.why(x, stop, notRemoved)
		case !ok:
			o.Reason = notSent
		default:
			gone, o, stop = s.remove(x, key, user, was, r.Seen)
		}
		if !gone {
			removals = append(removals, o)
		}
	}
	return "", removals
}

// remove moves one file to Bambuddy's trash, if it is still as the person saw it. It tells whether it was gone before, or
// what became of it, and stop if no other may be tried.
func (s *Server) remove(x *job, key string, user bambuddy.User, was store.Sent, seen string) (gone bool, o outcome, stop error) {
	o = outcome{ID: was.ID, Name: was.Name, State: kept}
	f, err := s.look(s.life, key, user, was)
	if err == nil {
		switch {
		case f.Problem != "":
			o.Reason = f.Problem
			return false, o, nil
		case !strings.HasPrefix(seen, s.thisRun()):
			o.Reason = outOfDate
			return false, o, nil
		case !hmac.Equal([]byte(f.Seen), []byte(seen)):
			o.Reason = otherNow
			return false, o, nil
		}
		var toTrash bool
		if err = s.life.Err(); err == nil {
			toTrash, err = s.bambuddy.Remove(s.life, key, was.ID)
		}
		switch {
		case bambuddy.Unclear(err):
			o.State = unknown
		case err == nil && toTrash:
			o.State = trashed
		case err == nil:
			o.State, o.Reason, stop = deleted, "Bambuddy did not put it into its trash.", errForGood
		}
	}
	gone = errors.Is(err, bambuddy.ErrGone)
	if err != nil && !gone {
		o.Reason = s.why(x, err, notRemoved)
		return false, o, err
	}
	ctx, cancel := outlast(s.life, grace)
	defer cancel()
	if err := s.st.ForgetSent(ctx, x.account, was.Server, was.ID); err != nil {
		s.log.Error().Err(err).Str("account", x.account).Msg("A file that was removed from Bambuddy is not forgotten")
	}
	return gone, o, stop
}

const notRemoved = "A file was not removed from Bambuddy, or it is not known"

// why is an error in words for the person, and in the log.
func (s *Server) why(x *job, err error, message string) string {
	s.log.Warn().Err(pathless(err)).Str("account", x.account).Msg(message)
	for _, known := range []error{errForGood, bambuddy.ErrKey, bambuddy.ErrRights, bambuddy.ErrRead, bambuddy.ErrDelete, bambuddy.ErrFailed} {
		if errors.Is(err, known) {
			return err.Error() + "."
		}
	}
	if s.life.Err() != nil {
		return "The server was stopped."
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
