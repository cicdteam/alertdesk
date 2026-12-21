// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package web serves the single-page app built into web/dist.
package web

import (
	"embed"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// all: keeps dist/.keep, so the package builds before the app is built.
//
//go:embed all:dist
var dist embed.FS

// Dist returns the embedded build output, rooted at web/dist.
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // unreachable: fs.Sub fails only on an invalid path
	}
	return sub
}

// Handler serves the app in fsys to GET and HEAD. Existing files are served
// as they are; any other path outside /api/ and /assets/ gets index.html so
// client-side routes load the app. Files under assets/ have hashed names and
// are cached for a year; a missing one is a 404, never the HTML of the app.
// Everything else is revalidated on each load. Without index.html in fsys
// the app is not built and the answer is 503. Files of fsys must implement
// io.Seeker, as those of embed.FS and fstest.MapFS do.
func Handler(fsys fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p := path.Clean("/" + r.URL.Path)
		if p == "/api" || strings.HasPrefix(p, "/api/") {
			http.NotFound(w, r)
			return
		}
		name := p[1:]
		if strings.HasPrefix(name, "assets/") {
			if !serveFile(w, r, fsys, name, "public, max-age=31536000, immutable") {
				http.NotFound(w, r)
			}
			return
		}
		if serveFile(w, r, fsys, name, "no-cache") || serveFile(w, r, fsys, "index.html", "no-cache") {
			return
		}
		http.Error(w, "UI is not built: run make web", http.StatusServiceUnavailable)
	})
}

// serveFile serves the regular file name of fsys with the given
// Cache-Control and reports whether there was one to serve.
func serveFile(w http.ResponseWriter, r *http.Request, fsys fs.FS, name, cacheControl string) bool {
	f, err := fsys.Open(name)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	content, ok := f.(io.ReadSeeker)
	if !ok {
		return false
	}
	w.Header().Set("Cache-Control", cacheControl)
	http.ServeContent(w, r, name, fi.ModTime(), content)
	return true
}
