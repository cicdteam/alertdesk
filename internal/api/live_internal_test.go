// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestLiveDropsExpired(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var l live[string]
	l.store(1, "old", now)
	l.store(2, "new", now.Add(graphCacheTTL))
	if _, ok := l.cache[1]; ok || len(l.cache) != 1 {
		t.Errorf("cache = %v, want only the live entry 2", l.cache)
	}
}

// A viewer that leaves gets its own error; the query goes on, and its answer
// is there for the next one.
func TestLiveOutlivesViewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		var l live[string]
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		_, err := l.get(ctx, 1, now, func(ctx context.Context) (string, bool, error) {
			time.Sleep(2 * time.Second)
			return "answer", ctx.Err() == nil, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("get of a viewer that left = %v, want %v", err, context.DeadlineExceeded)
		}
		time.Sleep(2 * time.Second)
		got, err := l.get(t.Context(), 1, now, func(context.Context) (string, bool, error) {
			return "", false, errors.New("queried again")
		})
		if got != "answer" || err != nil {
			t.Errorf("get after it = %q, %v, want the kept answer", got, err)
		}
	})
}
