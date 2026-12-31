package program

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// asConverter makes this program a converter instead of running the tests.
const asConverter = "FCL_TEST_CONVERTER"

func TestMain(m *testing.M) {
	if os.Getenv(asConverter) != "" {
		convertAnything(os.Stdin, os.Stdout)
		return
	}
	os.Exit(m.Run())
}

// convertAnything finds a triangle and two bodies in every design. internal/convert describes the format.
func convertAnything(in io.Reader, out io.Writer) {
	r := bufio.NewReader(in)
	for {
		var n uint32
		var size uint64
		if binary.Read(r, binary.BigEndian, &n) != nil {
			return
		}
		h := make([]byte, n)
		_, _ = io.ReadFull(r, h)
		var req struct{ ID, Op string }
		if json.Unmarshal(h, &req) != nil || binary.Read(r, binary.BigEndian, &size) != nil || req.Op == "end" {
			return
		}
		_, _ = io.CopyN(io.Discard, r, int64(size))
		reply, data := map[string]any{"id": req.ID}, new(bytes.Buffer)
		if req.Op == "3mf" {
			z := zip.NewWriter(data)
			_, _ = z.Create("[Content_Types].xml")
			_, _ = z.Create("3D/3dmodel.model")
			_ = z.Close()
		} else {
			reply["bodies"] = []map[string]any{{"name": "Body", "label": "Jar", "kind": "body", "visible": true}, {"name": "Body001", "label": "Lid", "kind": "body"}}
			_ = binary.Write(data, binary.LittleEndian, []uint32{3, 1})
			_ = binary.Write(data, binary.LittleEndian, []float32{10, 10, 0, 10})
			_ = binary.Write(data, binary.LittleEndian, []uint32{0, 1, 2})
			_ = binary.Write(data, binary.LittleEndian, []uint16{0, 0, 0, math.MaxUint16, 0, 0, 0, math.MaxUint16, 0})
		}
		h, _ = json.Marshal(reply)
		b := append(binary.BigEndian.AppendUint32(nil, uint32(len(h))), h...)
		_, _ = out.Write(append(binary.BigEndian.AppendUint64(b, uint64(data.Len())), data.Bytes()...))
	}
}

// The examples in docs/api.md run as they are, one after another, against a real server.
func TestExamplesInAPIDocument(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil && os.Getenv("CI") == "" {
			t.Skip("this needs " + tool)
		}
	}
	text, err := os.ReadFile("../docs/api.md")
	require.NoError(t, err)
	blocks := regexp.MustCompile("(?ms)^```sh\n(.*?)^```$").FindAllSubmatch(text, -1)
	require.NotEmpty(t, blocks)
	require.Equal(t, 2*len(blocks), bytes.Count(text, []byte("```")), "every example must run")
	script := "set -euo pipefail\n"
	for _, b := range blocks {
		script += string(b[1])
	}
	require.Contains(t, script, "limit=500")
	script = strings.ReplaceAll(script, "limit=500", "limit=1") // so that there is more than one page

	data, lib, dir := t.TempDir(), t.TempDir(), t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(lib, "ann", "kitchen"), 0o755))
	for _, name := range []string{"Jar", "Ladle", "Hook"} {
		require.NoError(t, os.WriteFile(filepath.Join(lib, "ann", "kitchen", name+".FCStd"), []byte(name), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Salt Jar v1.FCStd"), []byte("a design\n"), 0o644))
	self, err := os.Executable()
	require.NoError(t, err)
	t.Setenv(asConverter, "1")
	listen := freePort(t)
	s := newServe(t, "--data", data, "--library", lib, "--local-user", "ann", "--listen", listen, "--converter", "exec:"+self)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	defer func() { stop(); assert.NoError(t, <-done) }()
	base := "http://" + listen
	require.Eventually(t, func() bool { _, list := get(t, base+"/api/v1/designs"); return strings.Contains(list, `"total":3`) }, 30*time.Second, 50*time.Millisecond)

	r, err := http.Post(base+"/api/v1/tokens", "application/json", strings.NewReader(`{"name":"docs","write":true}`))
	require.NoError(t, err)
	defer r.Body.Close()
	var made struct{ Token string }
	require.NoError(t, json.NewDecoder(r.Body).Decode(&made))
	require.NotEmpty(t, made.Token)

	limit, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(limit, "bash", "-c", script)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LIBRARIAN=" + base, "TOKEN=" + made.Token}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)

	for _, want := range []string{"\tkitchen\tLadle\t", "\tkitchen\tHook\t", `["size/small"]`, `["public","size/small"]`, "kitchen/Salt Jar v2.FCStd\n", "412 changed\n", "Body001\tLid"} {
		assert.Contains(t, string(out), want)
	}
	read := func(name string) string {
		b, err := os.ReadFile(name)
		assert.NoError(t, err)
		return string(b)
	}
	const before, after = "a design\n", "a design\nanother state\n"
	// The last example moves the design. That takes the files that the lists have, and v2 may be too new for them.
	assert.Equal(t, after, read(filepath.Join(lib, "ann", "kitchen", "jars", "Salt Jar v1.FCStd")))
	v2 := filepath.Join(lib, "ann", "kitchen", "jars", "Salt Jar v2.FCStd")
	if _, err := os.Stat(v2); err != nil {
		v2 = filepath.Join(lib, "ann", "kitchen", "Salt Jar v2.FCStd")
	}
	assert.Equal(t, after, read(v2))
	assert.Equal(t, before, read(filepath.Join(dir, "before.FCStd")))
	models, _ := filepath.Glob(filepath.Join(dir, "*.3mf"))
	require.Len(t, models, 1)
	assert.True(t, strings.HasPrefix(read(models[0]), "PK"))
}

// Each setting is in docs/deploying.md, and it names none that does not exist.
func TestSettingsAreDocumented(t *testing.T) {
	text, err := os.ReadFile("../docs/deploying.md")
	require.NoError(t, err)
	var o Options
	k, err := kong.New(&o)
	require.NoError(t, err)
	known := map[string]bool{"OIDC_CLIENT_SECRET": true, "LIBRARIAN_KEY": true}
	require.NoError(t, kong.Visit(k.Model, func(n kong.Visitable, next kong.Next) error {
		if f, ok := n.(*kong.Flag); ok {
			for _, name := range f.Tag.Envs {
				known[name] = true
			}
		}
		return next(nil)
	}))
	require.Greater(t, len(known), 10)
	for name := range known {
		assert.Contains(t, string(text), "| `"+name+"` |")
	}
	for _, name := range regexp.MustCompile(`FCL_[A-Z_]+`).FindAllString(string(text), -1) {
		assert.True(t, known[name], name)
	}
}
