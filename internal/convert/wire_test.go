package convert

import (
	"bufio"
	"context"
	"encoding/binary"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fake answers a client as the container would, with serve in its place.
func fake(t *testing.T, serve func(r *bufio.Reader, w io.Writer)) *Client {
	t.Helper()
	return &Client{Dial: func(context.Context) (io.ReadWriteCloser, error) {
		client, server := net.Pipe()
		go func() {
			defer server.Close()
			serve(bufio.NewReader(server), server)
		}()
		return client, nil
	}}
}

func file(path, data string) File {
	return File{Path: path, Data: strings.NewReader(data), Size: int64(len(data))}
}

func preview(id string) Request {
	return Request{ID: id, Op: "preview", Main: "Hook.FCStd", Files: []File{file("Hook.FCStd", "zip")}}
}

func run(c *Client, reqs ...Request) ([]Reply, error) {
	var replies []Reply
	err := c.Batch(context.Background(), slices.Values(reqs), func(r Reply) { replies = append(replies, r) })
	return replies, err
}

// raw is a frame with whatever lengths a hostile converter claims.
func raw(headerSize uint32, header string, bodySize uint64, body string) []byte {
	b := binary.BigEndian.AppendUint32(nil, headerSize)
	b = append(b, header...)
	b = binary.BigEndian.AppendUint64(b, bodySize)
	return append(b, body...)
}

// allocated returns how many bytes f allocated.
func allocated(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// refuses checks that a converter's answer gives an error containing want, cheaply and without a reply.
func refuses(t *testing.T, want string, answer []byte) {
	t.Helper()
	c := fake(t, func(r *bufio.Reader, w io.Writer) {
		_, _, _ = readFrame[requestHeader](r)
		_, _ = w.Write(answer)
	})
	var replies []Reply
	var err error
	used := allocated(func() { replies, err = run(c, preview("a")) })
	assert.ErrorContains(t, err, want)
	assert.Empty(t, replies)
	assert.Less(t, used, uint64(8<<20))
}

func TestRoundTrip(t *testing.T) {
	var header requestHeader
	var body []byte
	var last requestHeader
	done := make(chan struct{})
	c := fake(t, func(r *bufio.Reader, w io.Writer) {
		defer close(done)
		header, body, _ = readFrame[requestHeader](r)
		_ = writeFrame(w, replyHeader{ID: "a", Bodies: []Body{{Name: "Body", Label: "Lid ü", Kind: "body", Visible: true}}}, file("", "mesh"))
		last, _, _ = readFrame[requestHeader](r)
	})
	replies, err := run(c, Request{ID: "a", Op: "3mf", Main: "Box/Lid v2.FCStd", Bodies: []string{"Body"},
		Files: []File{file("Box/Lid v2.FCStd", "main file"), file("Parts/Empty.FCStd", "")}})
	require.NoError(t, err)
	<-done
	assert.Equal(t, requestHeader{ID: "a", Op: "3mf", Main: "Box/Lid v2.FCStd", Bodies: []string{"Body"},
		Files: []fileHeader{{Path: "Box/Lid v2.FCStd", Size: 9}, {Path: "Parts/Empty.FCStd", Size: 0}}}, header)
	assert.Equal(t, "main file", string(body))
	assert.Equal(t, []Reply{{ID: "a", Bodies: []Body{{Name: "Body", Label: "Lid ü", Kind: "body", Visible: true}}, Data: []byte("mesh")}}, replies)
	assert.Equal(t, "end", last.Op)
}

func TestRefusesHugeHeader(t *testing.T) {
	refuses(t, "header", raw(1<<20+1, `{"id":"a"}`, 0, ""))
	refuses(t, "header", raw(1<<32-1, `{"id":"a"}`, 0, ""))
}

func TestRefusesHugeBody(t *testing.T) {
	h := `{"id":"a"}`
	refuses(t, "body", raw(uint32(len(h)), h, 500<<20+1, "x"))
	refuses(t, "body", raw(uint32(len(h)), h, 1<<64-1, "x"))
}

func TestReplyForUnknownID(t *testing.T) {
	h := `{"id":"b"}`
	refuses(t, "another request", raw(uint32(len(h)), h, 0, ""))
}

func TestUnknownReason(t *testing.T) {
	h := `{"id":"a","reason":"<b>"}`
	refuses(t, "reason", raw(uint32(len(h)), h, 0, ""))
}

func TestTruncatedStream(t *testing.T) {
	h := `{"id":"a"}`
	whole := raw(uint32(len(h)), h, 4, "mesh")
	for n := range whole {
		refuses(t, "EOF", whole[:n])
	}
	// A large body that is within the limit, but never comes.
	refuses(t, "EOF", raw(uint32(len(h)), h, 500<<20, "x"))
	refuses(t, "header", raw(3, "{{{", 0, ""))
}
