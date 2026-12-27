package web

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	fileRef   = regexp.MustCompile(`(?:src|href)="(/static/[^"]*)"`)
	imports   = regexp.MustCompile(`from '\./([^']*)'`)
	inline    = regexp.MustCompile(`(?i)<style|<script[^>]*>[^<]|\sstyle=|\son[a-z]+=|javascript:`)
	elsewhere = regexp.MustCompile(`(?:https?:)?//[a-z0-9-]+\.[a-z]`)
	asHTML    = regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|createContextualFragment|DOMParser|\beval\(|new Function`)
)

// The page works under its own policy: nothing inline, nothing from elsewhere, and all it asks for is there.
func TestPage(t *testing.T) {
	f := newFixture(t)
	page := f.send(f.request("GET", "/?q=x", "")) // nobody has signed in
	require.Equal(t, 200, page.StatusCode)
	assert.Equal(t, "text/html; charset=utf-8", page.Header.Get("Content-Type"))
	assert.Equal(t, "default-src 'self'", page.Header.Get("Content-Security-Policy"))
	assert.Empty(t, inline.FindString(page.body))

	files := map[string]string{"index.html": page.body}
	var want []string
	for _, m := range fileRef.FindAllStringSubmatch(page.body, -1) {
		want = append(want, m[1])
	}
	for len(want) > 0 {
		target := want[0]
		want = want[1:]
		r := f.send(f.request("GET", target, ""))
		require.Equal(t, 200, r.StatusCode, target)
		files[target[len("/static/"):]] = r.body
		assert.Equal(t, http.StatusNotModified, f.send(f.request("GET", target, "", "If-None-Match", r.Header.Get("ETag"))).StatusCode, target)
		for _, m := range imports.FindAllStringSubmatch(r.body, -1) {
			want = append(want, "/static/"+m[1])
		}
	}
	assert.Len(t, files, len(pageTypes), "each file is used")
	for name, content := range files {
		if name != "icon.svg" { // it names its format by an address
			assert.Empty(t, elsewhere.FindString(content), name)
		}
		assert.Empty(t, asHTML.FindString(content), name)
	}
	for _, target := range []string{"/static/", "/static/page.spec.js", "/static/..%2Fopenapi.yaml", "/index.html"} {
		assert.Equal(t, 404, f.send(f.request("GET", target, "")).StatusCode, target)
	}
}
