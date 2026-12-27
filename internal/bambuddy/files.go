package bambuddy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptrace"
	"slices"
	"strconv"
	"strings"
)

// User is whom a key belongs to.
type User struct {
	ID        int // 0 if Bambuddy has no users
	CanDelete bool
}

// User tells whose the key is.
func (c *Client) User(ctx context.Context, key string) (User, error) {
	var me struct {
		ID          *int     `json:"id"`
		Permissions []string `json:"permissions"`
	}
	if err := c.ask(ctx, http.MethodGet, "api/v1/auth/me", key, &me); err != nil {
		return User{}, err
	}
	if me.ID == nil || *me.ID < 0 {
		return User{}, errNonsense
	}
	return User{*me.ID, slices.Contains(me.Permissions, "library:delete_own") || slices.Contains(me.Permissions, "library:delete_all")}, nil
}

// File is a file in Bambuddy's library.
type File struct {
	Name       string
	Folder     int // 0 if in none
	FolderName string
	Size       int64
	SHA256     string // "" if Bambuddy doesn't know it
	User       int    // whose it is, 0 if nobody's
	External   bool   // it is on a disk outside of Bambuddy. For such a file there is no trash
}

// File looks up a file. It is ErrGone if there is none, if it is in the trash, or if it is somebody else's and the key
// can't see that.
func (c *Client) File(ctx context.Context, key string, id int) (File, error) {
	var f struct {
		ID         int     `json:"id"`
		Name       string  `json:"filename"`
		Folder     *int    `json:"folder_id"`
		FolderName *string `json:"folder_name"`
		Path       string  `json:"file_path"`
		Size       *int64  `json:"file_size"`
		SHA256     *string `json:"file_hash"`
		User       *int    `json:"created_by_id"`
		External   bool    `json:"is_external"`
	}
	err := c.ask(ctx, http.MethodGet, filePath(id), key, &f)
	switch {
	case errors.Is(err, errNotFound):
		return File{}, ErrGone
	case errors.Is(err, ErrRights):
		return File{}, ErrRead
	case err != nil:
		return File{}, err
	case f.ID != id || f.Name == "" || f.Path == "" || f.Size == nil:
		return File{}, errNonsense
	}
	// 1.4.1 always answers here that a file is not external. But only the paths of its own files are relative.
	external := f.External || strings.HasPrefix(f.Path, "/") || strings.ContainsAny(f.Path, `:\`)
	return File{f.Name, value(f.Folder), value(f.FolderName), *f.Size, value(f.SHA256), value(f.User), external}, nil
}

// Remove moves a file to Bambuddy's trash. It is ErrGone if it is there already. After an error that is
// Unclear the file may be gone. Look at the File before, as for an external one there is no trash; then trashed is false.
func (c *Client) Remove(ctx context.Context, key string, id int) (trashed bool, err error) {
	var answer struct {
		Trashed *bool `json:"trashed"`
	}
	left := false
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { left = true }})
	err = c.ask(ctx, http.MethodDelete, filePath(id), key, &answer)
	switch {
	case !left && Unclear(err):
		return false, fmt.Errorf("%w: it could not be asked in time", ErrFailed)
	case errors.Is(err, errNotFound):
		return false, ErrGone
	case errors.Is(err, ErrRights):
		return false, ErrDelete
	case err != nil:
		return false, err
	case answer.Trashed == nil:
		return false, errNonsense
	}
	return *answer.Trashed, nil
}

// Unclear tells whether Bambuddy may have done what it was asked although err came of it.
func Unclear(err error) bool {
	var unclear unclearError
	return errors.As(err, &unclear)
}

func filePath(id int) string { return "api/v1/library/files/" + strconv.Itoa(id) }

func (c *Client) ask(ctx context.Context, method, path, key string, v any) error {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.limit, listLimit))
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, c.Base.JoinPath(path).String(), nil)
	if err != nil {
		return ErrFailed
	}
	return c.do(r, key, v)
}

func value[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}
