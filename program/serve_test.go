package program

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	return l.Addr().String()
}

func newServe(t *testing.T, args ...string) *Serve {
	var o struct{ Serve }
	k, err := kong.New(&o)
	require.NoError(t, err)
	_, err = k.Parse(args)
	require.NoError(t, err)
	return &o.Serve
}

func get(t *testing.T, url string) (int, string) {
	r, err := http.Get(url)
	if err != nil {
		return 0, ""
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	require.NoError(t, err)
	return r.StatusCode, string(b)
}

func TestServe(t *testing.T) {
	data, lib := t.TempDir(), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(lib, "ann"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(lib, "ann", "Jar.FCStd"), []byte("1"), 0o644))
	// This one never answers, but hears when nobody waits any more.
	converter := filepath.Join(t.TempDir(), "converter")
	started := converter + ".started"
	require.NoError(t, os.WriteFile(converter, []byte("#!/bin/sh\ntouch "+started+"\nexec cat >/dev/null\n"), 0o755))
	listen, metrics := freePort(t), freePort(t)
	args := []string{"--data", data, "--library", lib, "--local-user", "ann"}
	first := newServe(t, append(args, "--listen", listen, "--metrics-listen", metrics, "--converter", "exec:"+converter)...)
	done := make(chan error, 1)
	go func() { done <- first.Run(t.Context()) }()
	base := "http://" + listen
	require.Eventually(t, func() bool { status, _ := get(t, base+"/healthz"); return status == 200 }, 10*time.Second, 10*time.Millisecond)
	_, me := get(t, base+"/api/v1/me")
	assert.Contains(t, me, `"local":true`)
	status, _ := get(t, base+"/metrics")
	assert.Equal(t, 404, status)
	status, text := get(t, "http://"+metrics+"/metrics")
	assert.Equal(t, 200, status)
	assert.Contains(t, text, "freecad_librarian_designs")
	status, _ = get(t, "http://"+metrics+"/api/v1/me")
	assert.Equal(t, 404, status)

	second := newServe(t, append(args, "--listen", freePort(t))...)
	short, end := context.WithTimeout(t.Context(), 5*time.Second)
	defer end()
	assert.ErrorContains(t, second.Run(short), "another server")

	// It must stop in the middle of a conversion, and with a page open.
	events, err := http.Get(base + "/api/v1/events")
	require.NoError(t, err)
	defer events.Body.Close()
	require.Eventually(t, func() bool { _, err := os.Stat(started); return err == nil }, 20*time.Second, 10*time.Millisecond)
	begin := time.Now()
	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGTERM))
	select {
	case err := <-done:
		assert.NoError(t, err)
		assert.Less(t, time.Since(begin), 5*time.Second)
	case <-time.After(20 * time.Second):
		require.Fail(t, "it does not stop")
	}

	// The next one gets the same data, and needs no converter.
	ctx, cancel := context.WithCancel(t.Context())
	third := newServe(t, append(args, "--listen", listen, "--converter", filepath.Join(data, "none.sock"))...)
	go func() { done <- third.Run(ctx) }()
	require.Eventually(t, func() bool { _, list := get(t, base+"/api/v1/designs"); return strings.Contains(list, "Jar") }, 10*time.Second, 10*time.Millisecond)
	cancel()
	assert.NoError(t, <-done)
}

func TestServeRefusals(t *testing.T) {
	args := []string{"--data", t.TempDir(), "--library", t.TempDir()}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer taken.Close()
	for _, more := range [][]string{
		{"--listen", freePort(t)}, // no sign-in
		{"--listen", "0.0.0.0:0", "--local-user", "ann"},
		{"--listen", taken.Addr().String(), "--local-user", "ann"},
		{"--listen", freePort(t), "--local-user", "ann", "--metrics-listen", taken.Addr().String()},
		{"--listen", freePort(t), "--local-user", "ann", "--converter", "exec: "},
		{"--listen", freePort(t), "--local-user", "ann", "--bambuddy-url", "prints.example.org"},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		assert.Error(t, newServe(t, append(args, more...)...).Run(ctx), more)
		assert.NoError(t, ctx.Err(), "it started: %v", more)
		cancel()
	}
}

func TestLibrarianKey(t *testing.T) {
	s := newServe(t, "--data", t.TempDir(), "--library", t.TempDir(), "--local-user", "ann", "--bambuddy-url", "http://b")
	for key, on := range map[string]bool{"": false, " ": false, "MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTIzNDU2Nzg5MDE=": true} {
		t.Setenv("LIBRARIAN_KEY", key)
		to, err := s.export()
		require.NoError(t, err)
		assert.Equal(t, on, to.Keys != nil)
		assert.NotNil(t, to.Bambuddy)
	}
	t.Setenv("LIBRARIAN_KEY", "c2hvcnQtc2VjcmV0")
	err := s.Run(t.Context())
	assert.ErrorContains(t, err, "LIBRARIAN_KEY")
	assert.NotContains(t, err.Error(), "c2hvcnQ")
}

func TestServeFromTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	for k, v := range map[string]string{"LISTEN": "127.0.0.1:1", "DATA": dir, "LIBRARY": dir, "CONVERTER": "c", "METRICS_LISTEN": "127.0.0.1:2", "LOCAL_USER": "l", "BAMBUDDY_URL": "http://b"} {
		t.Setenv("FCL_"+k, v)
	}
	s := newServe(t)
	assert.Equal(t, Serve{Listen: "127.0.0.1:1", Data: Dir(dir), Library: Dir(dir), Converter: "c", MetricsListen: "127.0.0.1:2", BambuddyURL: "http://b", AuthSettings: AuthSettings{LocalUser: "l"}}, *s)
}
