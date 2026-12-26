package convert

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// echo answers every request with its body, until the client ends the batch.
func echo(r *bufio.Reader, w io.Writer) {
	for {
		h, body, err := readFrame[requestHeader](r)
		if err != nil || h.Op == "end" {
			return
		}
		if writeFrame(w, replyHeader{ID: h.ID}, file("", string(body))) != nil {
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

func TestFileShorterThanItsSize(t *testing.T) {
	req := preview("a")
	req.Files[0].Size = 10
	_, err := run(fake(t, echo), req)
	assert.ErrorContains(t, err, "EOF")

	// The next file must not make up what the first one lacks.
	req = preview("a")
	req.Files[0].Size = 10
	req.Files = append(req.Files, file("Lid.FCStd", "enough to cover it"))
	_, err = run(fake(t, echo), req)
	assert.ErrorContains(t, err, "Hook.FCStd")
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
