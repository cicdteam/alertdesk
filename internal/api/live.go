// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"maps"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	graphCacheTTL  = 30 * time.Second
	graphCacheSize = 1000
)

type liveEntry[T any] struct {
	v       T
	expires time.Time
}

// live runs one backend query per alert at a time, shared by its viewers, and
// keeps an answer for graphCacheTTL, at most graphCacheSize of them. The zero
// value is ready to use.
type live[T any] struct {
	sf    singleflight.Group
	mu    sync.Mutex
	cache map[int64]liveEntry[T]
}

// get answers from the cache or through fetch, whose bool says whether to keep
// the answer. fetch outlives a viewer that leaves; get returns ctx's error then.
func (l *live[T]) get(ctx context.Context, id int64, now time.Time, fetch func(context.Context) (T, bool, error)) (T, error) {
	l.mu.Lock()
	e, hit := l.cache[id]
	l.mu.Unlock()
	if hit && now.Before(e.expires) {
		return e.v, nil
	}
	ch := l.sf.DoChan(strconv.FormatInt(id, 10), func() (any, error) {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), handlerTimeout)
		defer cancel()
		v, keep, err := fetch(fctx)
		if keep {
			l.store(id, v, now)
		}
		return v, err
	})
	select {
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	case r := <-ch:
		return r.Val.(T), r.Err
	}
}

// store caches v and drops expired entries, so the cache holds only the
// answers of the last graphCacheTTL.
func (l *live[T]) store(id int64, v T, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	maps.DeleteFunc(l.cache, func(_ int64, e liveEntry[T]) bool { return !now.Before(e.expires) })
	if l.cache == nil || len(l.cache) >= graphCacheSize {
		l.cache = map[int64]liveEntry[T]{}
	}
	l.cache[id] = liveEntry[T]{v: v, expires: now.Add(graphCacheTTL)}
}
