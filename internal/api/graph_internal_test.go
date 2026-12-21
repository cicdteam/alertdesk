// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api

import (
	"testing"
	"time"
)

func TestGraphCacheDropsExpired(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	h := &graphHandler{cache: map[int64]graphEntry{}}
	h.store(1, graphEntry{expires: now.Add(time.Second)}, now)
	h.store(2, graphEntry{expires: now.Add(time.Minute)}, now.Add(2*time.Second))
	if _, ok := h.cache[1]; ok || len(h.cache) != 1 {
		t.Errorf("cache keys = %v, want only the live entry 2", h.cache)
	}
}
