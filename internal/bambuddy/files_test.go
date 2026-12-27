package bambuddy

import (
	"context"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The answers are those of a Bambuddy 1.4.1.
func TestFile(t *testing.T) {
	const rest = `"filename":"Hook v1.3mf","file_size":320,"file_hash":"abc"`
	file := func(answer string) (File, error) { return start(t, &fake{answer: answer}).File(t.Context(), key, 5) }
	f, err := file(`{"id":5,` + rest + `,"file_path":"archive/library/files/x.3mf","folder_id":7,"folder_name":"Lids","created_by_id":2,"is_external":false}`)
	require.NoError(t, err)
	assert.Equal(t, File{"Hook v1.3mf", 7, "Lids", 320, "abc", 2, false}, f)
	f, err = file(`{"id":5,` + rest + `,"file_path":"archive/library/files/x.3mf","folder_id":null,"folder_name":null,"created_by_id":null,"is_external":false}`)
	require.NoError(t, err)
	assert.Equal(t, File{Name: "Hook v1.3mf", Size: 320, SHA256: "abc"}, f)
	for _, external := range []string{`"file_path":"/mnt/nas/Hook v1.3mf","is_external":false`, `"file_path":"C:\\x.3mf"`, `"file_path":"\\\\nas\\x.3mf"`, `"file_path":"x.3mf","is_external":true`} {
		f, err = file(`{"id":5,` + rest + `,` + external + `}`)
		require.NoError(t, err)
		assert.True(t, f.External, external)
	}
	for _, bad := range []string{`{}`, `[]`, `x`, `{"id":6,` + rest + `,"file_path":"x"}`, `{"id":5,` + rest + `}`, `{"id":5,"filename":"x","file_path":"x"}`, `{"id":5,"file_path":"x","file_size":1}`} {
		_, err = file(bad)
		assert.ErrorIs(t, err, ErrFailed, bad)
	}
}

func TestUser(t *testing.T) {
	for answer, want := range map[string]User{
		`{"id":2,"username":"x","permissions":["library:read_own"]}`: {2, false},
		`{"id":2,"permissions":["library:delete_own"]}`:              {2, true},
		`{"id":0,"permissions":["library:delete_all"]}`:              {0, true},
	} {
		u, err := start(t, &fake{answer: answer}).User(t.Context(), key)
		require.NoError(t, err)
		assert.Equal(t, want, u)
	}
	for _, bad := range []string{`{}`, `{"id":null}`, `{"id":-1}`, `x`} {
		_, err := start(t, &fake{answer: bad}).User(t.Context(), key)
		assert.ErrorIs(t, err, ErrFailed, bad)
	}
}

func TestRemove(t *testing.T) {
	var asked []string
	status, answer := 200, `{"status":"success","message":"File moved to trash","trashed":true}`
	c := start(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.Method+" "+r.URL.RequestURI())
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	trashed, err := c.Remove(t.Context(), key, 5)
	require.NoError(t, err)
	assert.True(t, trashed)
	assert.Equal(t, []string{"DELETE /base/api/v1/library/files/5"}, asked)
	answer = `{"status":"success","message":"File deleted","trashed":false}`
	trashed, err = c.Remove(t.Context(), key, 5)
	require.NoError(t, err)
	assert.False(t, trashed)
	answer = `{"SECRET":1}`
	_, err = c.Remove(t.Context(), key, 5)
	assert.True(t, Unclear(err))
	for code, want := range map[int]error{401: ErrKey, 403: ErrDelete, 404: ErrGone, 302: ErrFailed, 429: ErrFailed, 500: ErrFailed, 502: ErrFailed, 503: ErrFailed} {
		status = code
		_, err = c.Remove(t.Context(), key, 5)
		assert.ErrorIs(t, err, want, code)
		assert.Equal(t, code >= 500, Unclear(err), code)
		assert.NotContains(t, err.Error(), "SECRET")
	}
	for code, want := range map[int]error{401: ErrKey, 403: ErrRead, 404: ErrGone, 500: ErrFailed} {
		status = code
		_, err = c.File(t.Context(), key, 5)
		assert.ErrorIs(t, err, want, code)
	}
}

// What never left can't have removed anything.
func TestRemoveThatNeverLeft(t *testing.T) {
	c := start(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("it was asked") }))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := c.Remove(ctx, key, 5)
	assert.ErrorIs(t, err, ErrFailed)
	assert.False(t, Unclear(err))
	c.HTTP = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}}
	c.limit = 20 * time.Millisecond
	_, err = c.Remove(t.Context(), key, 5)
	assert.ErrorIs(t, err, ErrFailed)
	assert.False(t, Unclear(err))
}

func TestAddress(t *testing.T) {
	for given, want := range map[string]string{
		"https://Prints.example.org/": "https://prints.example.org",
		"http://127.0.0.1:80/Base//":  "http://127.0.0.1:80/Base",
	} {
		c, err := Parse(given)
		require.NoError(t, err)
		assert.Equal(t, want, c.Address())
	}
}
