// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
)

// heavyAnswers is how many heavy answers one replica builds at a time: with 1 a
// slow search of the feed would hold up everybody else on the replica. Under
// the chart's limit of 512 MiB two answers of 5000 alerts of 12 KiB each, about
// what a single poll can bring at most, peak at 494 MiB with the poll beside
// them, while three are OOM-killed; three of 6 KiB an alert peak at 483 MiB.
// ponytail: finished answers that wait for slow clients are not counted, so
// alerts that large fit only while the clients read quickly; a budget of
// unsent bytes if that is ever met.
const heavyAnswers = 2

// slots bounds the answers in work that may each hold every firing alert.
type slots chan struct{}

// run returns what f does in a slot, waiting for one until ctx is done.
func (s slots) run(ctx context.Context, f func() error) error {
	select {
	case s <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("waiting for other answers: %w", ctx.Err())
	}
	defer func() { <-s }()
	return f()
}

// limit runs next in a slot, waiting for one as long as the request lasts, and
// gzips the body when the client takes it. The finished answer is sent after
// the slot is free again, so a slow client holds none.
func (s slots) limit(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Accept-Encoding")
		b := builtAnswer{ResponseWriter: w, code: http.StatusOK}
		if err := s.run(r.Context(), func() error { b.build(next, r); return nil }); err != nil {
			internalError(w, r, err)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(b.body.Len()))
		w.WriteHeader(b.code)
		if _, err := w.Write(b.body.Bytes()); err != nil {
			slog.Error("writing response", "err", err)
		}
	}
}

// builtAnswer keeps the status and the body, gzipped with zw, instead of
// sending them.
type builtAnswer struct {
	http.ResponseWriter
	code int
	body bytes.Buffer
	zw   *gzip.Writer // nil: plain
}

func (b *builtAnswer) build(next http.HandlerFunc, r *http.Request) {
	if !acceptsGzip(r.Header) {
		next(b, r)
		return
	}
	b.Header().Set("Content-Encoding", "gzip")
	b.zw, _ = gzip.NewWriterLevel(&b.body, gzip.BestSpeed) // fails on a bad level only
	next(b, r)
	_ = b.zw.Close() // the buffer takes every write
	b.zw = nil       // its tables are larger than most bodies: not kept while sending
}

// WriteHeader starts the answer over: nothing is sent yet, so an error may
// replace a body written in part.
func (b *builtAnswer) WriteHeader(code int) {
	b.code = code
	b.body.Reset()
	if b.zw != nil {
		b.zw.Reset(&b.body)
	}
}

func (b *builtAnswer) Write(p []byte) (int, error) {
	if b.zw != nil {
		return b.zw.Write(p)
	}
	return b.body.Write(p)
}

// acceptsGzip reports whether Accept-Encoding names gzip, not with q=0. A bare
// * is not taken for it: plain is always right.
func acceptsGzip(h http.Header) bool {
	for v := range strings.SplitSeq(strings.Join(h.Values("Accept-Encoding"), ","), ",") {
		coding, param, _ := strings.Cut(strings.ToLower(v), ";")
		if strings.TrimSpace(coding) != "gzip" {
			continue
		}
		q, weighted := strings.CutPrefix(strings.TrimSpace(param), "q=")
		weight, err := strconv.ParseFloat(q, 64)
		return !weighted || err == nil && weight > 0
	}
	return false
}
