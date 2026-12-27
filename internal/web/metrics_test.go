package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

// metrics reads all numbers, by name and labels.
func metrics(t *testing.T, f *fixture) map[string]int64 {
	t.Helper()
	w := &recorder{header: http.Header{}}
	f.Metrics().ServeHTTP(w, f.request("GET", "/metrics", ""))
	out := map[string]int64{}
	for _, m := range regexp.MustCompile(`(?m)^([^#\s]+) (\d+)$`).FindAllStringSubmatch(w.body.String(), -1) {
		n, err := strconv.ParseInt(m[2], 10, 64)
		require.NoError(t, err)
		out[m[1]] = n
	}
	return out
}

// The names are in docs/deploying.md, and alerts depend on them.
func TestEachMetric(t *testing.T) {
	f := newFixture(t)
	f.put(f.ann, "Jar v1.FCStd", "jar")
	f.put(f.ann, "Hook v1.FCStd", "BAD hook")
	f.index(f.ann)
	got := metrics(t, f)
	assert.EqualValues(t, 2, got["librarian_designs"])
	assert.EqualValues(t, 2, got["librarian_queue_length"])
	assert.EqualValues(t, 2, got[`librarian_versions{conversion="waiting"}`])
	assert.Contains(t, got, `librarian_conversion_failures_total{cause="design"}`)
	assert.Contains(t, got, `librarian_conversion_failures_total{cause="converter"}`)
	assert.Contains(t, got, "librarian_conversion_stopped")

	f.convert()
	assert.Eventually(t, func() bool { return metrics(t, f)["librarian_queue_length"] == 0 }, 20*time.Second, 10*time.Millisecond)
	got = metrics(t, f)
	assert.EqualValues(t, 1, got[`librarian_conversion_failures_total{cause="design"}`])
	assert.EqualValues(t, 0, got[`librarian_conversion_failures_total{cause="converter"}`])

	// Bob's folder is gone, and Ann's is well.
	require.NoError(t, os.Remove(filepath.Join(f.root, "bob")))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	begin := time.Now().Unix()
	go func() { done <- f.lib.Run(ctx) }()
	defer func() { cancel(); assert.NoError(t, <-done) }()
	of := func(name string, a store.Account) string { return name + `{account="` + a.ID + `"}` }
	problem := func(a store.Account, reason string) string {
		return `librarian_library_problem{account="` + a.ID + `",reason="` + reason + `"}`
	}
	assert.Eventually(t, func() bool {
		got = metrics(t, f)
		return got[problem(f.bob.Account, "missing")] == 1 && got[of("librarian_last_scan_timestamp_seconds", f.ann.Account)] >= begin
	}, 20*time.Second, 10*time.Millisecond)
	assert.EqualValues(t, 0, got[of("librarian_last_scan_timestamp_seconds", f.bob.Account)])
	assert.Contains(t, got, problem(f.ann.Account, ""))
	assert.EqualValues(t, 0, got[problem(f.ann.Account, "")])

	// The folder of somebody who may not come in is nobody's problem.
	require.NoError(t, f.st.SetDisabled(t.Context(), f.bob.ID, true))
	for name := range metrics(t, f) {
		assert.NotContains(t, name, f.bob.ID)
	}
}
