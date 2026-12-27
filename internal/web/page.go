package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"net/http"

	"github.com/deweysasser/freecad-librarian/internal/store"
)

//go:embed static/index.html static/app.js static/viewer.js static/style.css static/icon.svg
var pageFiles embed.FS

// pageTypes has the files that the page consists of. They tell nothing about anybody, so they need no sign-in.
var pageTypes = map[string]string{
	"index.html": "text/html; charset=utf-8",
	"app.js":     "text/javascript; charset=utf-8",
	"viewer.js":  "text/javascript; charset=utf-8",
	"style.css":  "text/css; charset=utf-8",
	"icon.svg":   "image/svg+xml",
}

func (s *Server) page(w http.ResponseWriter, r *http.Request) { s.pageFile(w, r, "index.html") }

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	s.pageFile(w, r, r.PathValue("name"))
}

func (s *Server) pageFile(w http.ResponseWriter, r *http.Request, name string) {
	kind, ok := pageTypes[name]
	content, err := pageFiles.ReadFile("static/" + name)
	if !ok || err != nil {
		s.fail(w, r, store.ErrNotFound)
		return
	}
	sum := sha256.Sum256(content)
	w.Header().Set("Content-Type", kind)
	send(w, r, bytes.NewReader(content), hex.EncodeToString(sum[:]))
}
