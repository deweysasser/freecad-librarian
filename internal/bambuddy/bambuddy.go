// Package bambuddy puts files into the library of Bambuddy, which manages 3D printers, and moves such files to
// its trash. It never prints, and never empties the trash.
package bambuddy

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// These are for the person whose key it is. None has any of Bambuddy's own words, which only it can
// vouch for, so all are also fit for a log.
var (
	ErrKey    = errors.New("Bambuddy refused the API key")
	ErrRights = errors.New("Bambuddy does not let this API key manage its library, or not this folder")
	ErrFolder = errors.New("Bambuddy does not have this folder any more")
	ErrFailed = errors.New("Bambuddy could not be used")
	ErrRead   = errors.New("Bambuddy does not let this API key see its files. It needs “Read Status”, and its owner the right to see their own files")
	ErrDelete = errors.New("Bambuddy does not let this API key delete files. It needs “Manage Library”, and its owner the right to delete their own files")
	ErrGone   = errors.New("Bambuddy does not have this file any more, or it is in the trash")
)

const (
	maxAnswer   = 4 << 20
	maxDepth    = 50      // of folders in folders
	maxFolders  = 5000    // also those that are left out
	maxPaths    = 1 << 20 // bytes in the paths of all, as each repeats those above it
	listLimit   = 15 * time.Second
	uploadLimit = 10 * time.Minute // for 500 MB, which Bambuddy also examines before it answers
)

// Client talks to one Bambuddy, 1.4.1 or later.
type Client struct {
	Base  *url.URL
	HTTP  *http.Client  // nil for the usual one. It is never asked to follow a redirect
	limit time.Duration // for tests; 0 means those above
}

// Parse makes a client from the address that people use for Bambuddy in a browser.
func Parse(address string) (*Client, error) {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("it must be an address like https://bambuddy.example.org, without a name, password or anything after ? or #")
	}
	return &Client{Base: u}, nil
}

// Private tells whether nobody on the way can read what goes to Bambuddy.
func (c *Client) Private() bool {
	host := c.Base.Hostname()
	return c.Base.Scheme == "https" || host == "localhost" || net.ParseIP(host).IsLoopback()
}

// CheckKey refuses what can't be an API key.
func CheckKey(key string) error {
	odd := func(c rune) bool { return c <= ' ' || c > '~' }
	if key == "" || len(key) > 200 || strings.ContainsFunc(key, odd) {
		return errors.New("this can't be an API key: it has 1 to 200 letters, digits and signs, without spaces")
	}
	return nil
}

// Folder is a place in Bambuddy's library.
type Folder struct {
	ID   int
	Path string // the names from the top, with "/" between them
}

type folder struct {
	ID       int      `json:"id"`
	Name     string   `json:"name"`
	CanWrite *bool    `json:"can_write"`
	ReadOnly bool     `json:"external_readonly"`
	Children []folder `json:"children"`
}

// Folders lists the folders that the key's owner can add files to, each after the one it is in. It
// gives all or an error, also when there are too many.
func (c *Client) Folders(ctx context.Context, key string) ([]Folder, error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.limit, listLimit))
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base.JoinPath("api/v1/library/folders").String(), nil)
	if err != nil {
		return nil, ErrFailed
	}
	var tree []folder
	if err := c.do(r, key, &tree); err != nil {
		return nil, err
	}
	var out []Folder
	count, size := 0, 0
	var add func(above string, list []folder, depth int) error
	add = func(above string, list []folder, depth int) error {
		if len(list) > 0 && depth > maxDepth {
			return errTooMany
		}
		for _, f := range list {
			count++
			size += len(above) + len(f.Name)
			if f.ID < 1 || f.Name == "" {
				return errNonsense
			}
			if count > maxFolders || size > maxPaths {
				return errTooMany
			}
			path := above + f.Name
			if !f.ReadOnly && (f.CanWrite == nil || *f.CanWrite) {
				out = append(out, Folder{f.ID, path})
			}
			if err := add(path+"/", f.Children, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if err := add("", tree, 1); err != nil {
		return nil, err
	}
	return out, nil
}

// Upload adds a file to the library, in a folder or, with nil, at the top. A file with the same
// name or content stays as it is. The new one belongs to the key's owner, and its ID is returned.
func (c *Client) Upload(ctx context.Context, key string, folder *int, name string, data io.Reader, size int64) (id int, err error) {
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(c.limit, uploadLimit))
	defer cancel()
	target := c.Base.JoinPath("api/v1/library/files")
	if folder != nil {
		target.RawQuery = url.Values{"folder_id": {strconv.Itoa(*folder)}}.Encode()
	}
	// The form around the file, so that the file itself need not be in memory.
	var form bytes.Buffer
	w := multipart.NewWriter(&form)
	if _, err := w.CreateFormFile("file", Accepted(name)); err != nil {
		return 0, ErrFailed
	}
	begin := form.Len()
	if err := w.Close(); err != nil {
		return 0, ErrFailed
	}
	b := form.Bytes()
	body := io.MultiReader(bytes.NewReader(b[:begin]), io.LimitReader(data, size), bytes.NewReader(b[begin:]))
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), body)
	if err != nil {
		return 0, ErrFailed
	}
	r.ContentLength = int64(len(b)) + size
	r.Header.Set("Content-Type", w.FormDataContentType())
	var saved struct {
		ID int `json:"id"`
	}
	err = c.do(r, key, &saved)
	if err == nil && saved.ID < 1 {
		err = errNonsense
	}
	var unclear unclearError
	switch {
	case errors.Is(err, errNotFound) && folder != nil:
		return 0, ErrFolder
	case errors.As(err, &unclear):
		return 0, fmt.Errorf("%w. The file may have arrived all the same, so look in Bambuddy before you send it again", err)
	case err != nil:
		return 0, err
	}
	return saved.ID, nil
}

// Address stands for the server: the IDs of its files mean nothing on another one.
func (c *Client) Address() string {
	return strings.ToLower(c.Base.Scheme+"://"+c.Base.Host) + strings.TrimRight(c.Base.Path, "/")
}

// Accepted replaces what Bambuddy refuses in a name, because SD cards can't have it.
func Accepted(name string) string {
	return strings.Map(func(c rune) rune {
		if c < ' ' || strings.ContainsRune(`<>:"/\|?*`, c) {
			return '_'
		}
		return c
	}, name)
}

var (
	errNotFound = fmt.Errorf("%w: it answered 404. Is its address right?", ErrFailed)
	errTooMany  = fmt.Errorf("%w: it has too many folders to list, or too many inside each other", ErrFailed)
	errNonsense = unclearError{"its answer makes no sense"}
)

// unclearError is an ErrFailed after which Bambuddy may have done what it was asked, or may not.
type unclearError struct{ reason string }

func (e unclearError) Error() string { return ErrFailed.Error() + ": " + e.reason }
func (e unclearError) Unwrap() error { return ErrFailed }

// do sends a request and reads the answer into v. Its errors say nothing that came from Bambuddy.
func (c *Client) do(r *http.Request, key string, v any) error {
	r.Header.Set("X-API-Key", key)
	client := http.Client{}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(r)
	if err != nil {
		return failure(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return ErrKey
	case resp.StatusCode == http.StatusForbidden:
		return ErrRights
	case resp.StatusCode == http.StatusNotFound:
		return errNotFound
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return fmt.Errorf("%w: it sends requests on to another address, which is not followed", ErrFailed)
	case r.Method == http.MethodDelete && resp.StatusCode >= 500: // it can have failed after the file was gone
		return unclearError{fmt.Sprintf("it answered %d", resp.StatusCode)}
	case resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout: // of a proxy before it
		return unclearError{fmt.Sprintf("it answered %d", resp.StatusCode)}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return fmt.Errorf("%w: it answered %d", ErrFailed, resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return failure(err)
	}
	if len(b) > maxAnswer || json.Unmarshal(b, v) != nil {
		return errNonsense
	}
	return nil
}

// failure describes an error without its own text, which can quote the answer.
func failure(err error) error {
	var dial *net.OpError
	var certificate *tls.CertificateVerificationError
	switch {
	case errors.As(err, &certificate):
		return fmt.Errorf("%w: its certificate can't be verified", ErrFailed)
	case errors.As(err, &dial) && dial.Op == "dial":
		return fmt.Errorf("%w: it can't be reached", ErrFailed)
	case errors.Is(err, context.Canceled):
		return unclearError{"it was given up"}
	case errors.Is(err, context.DeadlineExceeded):
		return unclearError{"it took too long"}
	}
	return unclearError{"the connection broke off"}
}
