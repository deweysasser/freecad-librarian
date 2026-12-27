package convert

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echo answers every request with its body, until the client ends the batch.
func echo(r *bufio.Reader, w io.Writer) {
	for {
		h, body, err := readFrame[requestHeader](r, maxBody)
		if err != nil || h.Op == "end" {
			return
		}
		if writeFrame(w, encode(replyHeader{ID: h.ID}), file("", string(body))) != nil {
			return
		}
	}
}

func TestBatchKeepsOrder(t *testing.T) {
	replies, err := run(fake(t, echo), preview("a"), preview("b"), preview("c"))
	require.NoError(t, err)
	assert.Equal(t, []Reply{{ID: "a", Data: []byte("zip")}, {ID: "b", Data: []byte("zip")}, {ID: "c", Data: []byte("zip")}}, replies)
}

// A request that can't be sent is answered here, and must not cost the others in its batch.
func TestTooLargeRequestFailsAlone(t *testing.T) {
	big := preview("big")
	big.Files = append(big.Files, File{Path: "Big.FCStd", Data: strings.NewReader(""), Size: maxBody})
	replies, err := run(fake(t, echo), big, preview("b"))
	require.NoError(t, err)
	require.Len(t, replies, 2)
	assert.Equal(t, "big", replies[0].ID)
	assert.Equal(t, "failed", replies[0].Reason)
	assert.Contains(t, replies[0].Detail, "500 MB")
	assert.Equal(t, Reply{ID: "b", Data: []byte("zip")}, replies[1])
}

func TestTooLargeHeaderFailsAlone(t *testing.T) {
	big := preview("big")
	big.Bodies = []Chosen{{Name: strings.Repeat("x", maxHeader)}}
	replies, err := run(fake(t, echo), big, preview("b"))
	require.NoError(t, err)
	require.Len(t, replies, 2)
	assert.Equal(t, "failed", replies[0].Reason)
	assert.Contains(t, replies[0].Detail, "too large")
	assert.Equal(t, Reply{ID: "b", Data: []byte("zip")}, replies[1])
}

// Something else may cut a file short while it is sent. The next file must not make up what it lacks.
func TestShrinkingFileFailsAlone(t *testing.T) {
	req := preview("a")
	req.Files[0].Size = 10
	req.Files = append(req.Files, file("Lid.FCStd", "enough to cover it"))
	replies, err := run(fake(t, echo), req, preview("b"))
	require.NoError(t, err)
	require.Len(t, replies, 2)
	assert.Equal(t, Reply{ID: "a", Reason: "failed", Detail: `"Hook.FCStd" changed while it was read`}, replies[0])
	assert.Equal(t, Reply{ID: "b", Data: []byte("zip")}, replies[1])
}

func TestBatchIsLimited(t *testing.T) {
	reqs := make([]Request, MaxBatch+1)
	for i := range reqs {
		reqs[i] = preview(fmt.Sprint(i))
	}
	replies, err := run(fake(t, echo), reqs[:MaxBatch]...)
	require.NoError(t, err)
	assert.Len(t, replies, 20)
	for i := range reqs {
		reqs[i] = preview(fmt.Sprint(i))
	}
	_, err = run(fake(t, echo), reqs...)
	assert.ErrorContains(t, err, "more than 20")
}

func TestSilentConverterIsHungUpOn(t *testing.T) {
	gone := make(chan struct{})
	c := fake(t, func(r *bufio.Reader, _ io.Writer) {
		_, _ = io.Copy(io.Discard, r)
		close(gone)
	})
	c.limit = 50 * time.Millisecond
	_, err := run(c, preview("slow one")) // with a context that never ends
	assert.ErrorContains(t, err, `"slow one"`)
	assert.ErrorContains(t, err, "no reply within 50ms")
	<-gone
}

// The limit is for each request, not for the batch.
func TestLimitStartsAgain(t *testing.T) {
	c := fake(t, func(r *bufio.Reader, w io.Writer) {
		for {
			h, _, err := readFrame[requestHeader](r, maxBody)
			if err != nil || h.Op == "end" {
				return
			}
			time.Sleep(60 * time.Millisecond)
			_ = writeFrame(w, encode(replyHeader{ID: h.ID}))
		}
	})
	c.limit = 150 * time.Millisecond
	replies, err := run(c, preview("a"), preview("b"), preview("c"), preview("d"))
	require.NoError(t, err)
	assert.Len(t, replies, 4)
}

func TestCancelStopsABatch(t *testing.T) {
	c := fake(t, func(r *bufio.Reader, _ io.Writer) { _, _ = io.Copy(io.Discard, r) }) // never answers
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := c.Batch(ctx, slices.Values([]Request{preview("a")}), func(Reply) { t.Error("got a reply") })
	assert.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestSocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s")
	l, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer l.Close()
	go func() {
		conn, err := l.Accept()
		if err == nil {
			defer conn.Close()
			echo(bufio.NewReader(conn), conn)
		}
	}()
	replies, err := run(&Client{Dial: Socket(path)}, preview("a"))
	require.NoError(t, err)
	assert.Equal(t, "zip", string(replies[0].Data))

	_, err = run(&Client{Dial: Socket(path + "-absent")}, preview("a"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestCommand(t *testing.T) {
	// cat returns the request itself, which is a frame with the right ID.
	replies, err := run(&Client{Dial: Command("cat")}, preview("a"))
	require.NoError(t, err)
	assert.Equal(t, "zip", string(replies[0].Data))

	_, err = run(&Client{Dial: Command("true")}, preview("a"))
	assert.Error(t, err)
	_, err = run(&Client{Dial: Command("/nonexistent")}, preview("a"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestCommandGetsNoSecrets(t *testing.T) {
	for _, name := range []string{"LIBRARIAN_KEY", "OIDC_CLIENT_SECRET", "FCL_TEST_OTHER"} {
		t.Setenv(name, "value-of-"+name)
	}
	conn, err := Command("env")(t.Context())
	require.NoError(t, err)
	b, err := io.ReadAll(conn)
	require.NoError(t, err)
	_ = conn.Close()
	assert.Contains(t, string(b), "value-of-FCL_TEST_OTHER")
	assert.NotContains(t, string(b), "LIBRARIAN_KEY")
	assert.NotContains(t, string(b), "OIDC_CLIENT_SECRET")
}

// A converter that has answered everything may still refuse to take the last message.
func TestEndIsNotWaitedForLong(t *testing.T) {
	answerOnly := func(r *bufio.Reader, w io.Writer) {
		h, _, _ := readFrame[requestHeader](r, maxBody)
		_ = writeFrame(w, encode(replyHeader{ID: h.ID}))
		<-t.Context().Done()
	}
	for name, limit := range map[string]time.Duration{"limit": 200 * time.Millisecond, "context": time.Hour} {
		t.Run(name, func(t *testing.T) {
			c := fake(t, answerOnly)
			c.limit = limit
			ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
			defer cancel()
			replies := 0
			done := make(chan error, 1)
			go func() { done <- c.Batch(ctx, slices.Values([]Request{preview("a")}), func(Reply) { replies++ }) }()
			select {
			case err := <-done:
				require.NoError(t, err, "every reply was in")
				assert.Equal(t, 1, replies)
			case <-time.After(5 * time.Second):
				t.Fatal("still waiting")
			}
		})
	}
}

func TestUnreadableFileSaysWhy(t *testing.T) {
	req := preview("a")
	req.Files[0].Data = io.MultiReader(strings.NewReader("z"),
		iotest.ErrReader(&fs.PathError{Op: "read", Path: "/srv/library/ann/Hook.FCStd", Err: syscall.EIO}))
	replies, err := run(fake(t, echo), req, preview("b"))
	require.NoError(t, err)
	require.Len(t, replies, 2)
	assert.Equal(t, Reply{ID: "a", Reason: "failed", Detail: `"Hook.FCStd" could not be read: input/output error`}, replies[0])
	assert.Equal(t, Reply{ID: "b", Data: []byte("zip")}, replies[1])
}

// A 3MF of a large assembly takes longer than its preview. The worker has these limits less a minute, and the unit
// must not end a batch before.
func TestLimits(t *testing.T) {
	assert.Equal(t, 3*time.Minute, exchangeLimit("preview"))
	assert.Equal(t, 6*time.Minute, exchangeLimit("3mf"))
	worker, err := os.ReadFile("../../converter/worker.py")
	require.NoError(t, err)
	assert.Contains(t, string(worker), "'JOB_SECONDS', 120")
	assert.Contains(t, string(worker), "'EXPORT_SECONDS', 300")
	unit, err := os.ReadFile("../../deploy/freecad-convert@.service")
	require.NoError(t, err)
	assert.Contains(t, string(unit), "RuntimeMaxSec=105min\n")
	assert.Contains(t, string(unit), " --timeout=6300 ")
	assert.Less(t, MaxBatch*5*time.Minute, 105*time.Minute)
}
