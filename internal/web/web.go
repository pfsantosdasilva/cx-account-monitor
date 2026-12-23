// Package web holds the public dashboard: a static page that polls the read API,
// embedded in the API binary.
package web

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"fmt"
	"net/http"
	"time"
)

// The page runs only its own files and talks only to this origin.
const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"img-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

//go:embed static
var static embed.FS

// Paths are the request paths that Handler serves, the page first.
var Paths = []string{"/", "/assets/app.js", "/assets/style.css", "/assets/favicon.svg"}

type file struct {
	body        []byte
	contentType string
	etag        string
}

// Handler serves the dashboard files. It expects GET or HEAD on one of Paths:
// the router in front of it rejects other methods and paths.
func Handler() http.Handler {
	files := map[string]file{
		Paths[0]: load("index.html", "text/html; charset=utf-8"),
		Paths[1]: load("app.js", "text/javascript; charset=utf-8"),
		Paths[2]: load("style.css", "text/css; charset=utf-8"),
		Paths[3]: load("favicon.svg", "image/svg+xml"),
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", f.contentType)
		h.Set("ETag", f.etag)
		// Revalidated on every use, so that a new deploy is seen at once.
		h.Set("Cache-Control", "no-cache")
		if r.URL.Path == Paths[0] {
			h.Set("Content-Security-Policy", pageCSP)
		}
		// Answers If-None-Match with 304 and leaves the body out of a HEAD.
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.body))
	})
}

// load panics on a missing file, which is a build mistake that any test finds.
func load(name, contentType string) file {
	body, err := static.ReadFile("static/" + name)
	if err != nil {
		panic(err)
	}
	sum := sha256.Sum256(body)
	return file{body: body, contentType: contentType, etag: fmt.Sprintf(`"%x"`, sum[:16])}
}
