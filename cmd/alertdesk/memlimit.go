// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

// setMemoryLimit sets the Go soft memory limit to 90% of the container's
// memory limit, so the GC works harder near it instead of letting the
// container be OOM-killed. GOMEMLIMIT in the environment wins: the runtime
// has applied it already.
func setMemoryLimit() {
	if runtime.GOOS != "linux" || os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	limit, err := cgroupMemoryLimit(os.DirFS("/"))
	if err != nil {
		slog.Warn("reading the cgroup memory limit, soft memory limit left unset", "err", err)
		return
	}
	if limit == 0 {
		return
	}
	// ponytail: fixed 90%, make the ratio configurable if someone needs another.
	soft := limit * 9 / 10
	debug.SetMemoryLimit(soft)
	slog.Info("soft memory limit set from the cgroup", "gomemlimit", soft, "cgroup_limit", limit)
}

// cgroupMemoryLimit is the memory limit in bytes of the process's cgroup,
// read through fsys rooted at /, or 0 when the cgroup has none.
func cgroupMemoryLimit(fsys fs.FS) (int64, error) {
	b, err := fs.ReadFile(fsys, "proc/self/cgroup")
	if err != nil {
		return 0, err
	}
	// Lines are id:controllers:path. On a hybrid host the memory controller
	// is on v1 even though a v2 line exists, so a v1 memory line wins.
	v2, hasV2 := "", false
	for _, line := range strings.Split(string(b), "\n") {
		id, rest, _ := strings.Cut(line, ":")
		controllers, p, ok := strings.Cut(rest, ":")
		switch {
		case !ok:
		case id == "0" && controllers == "":
			v2, hasV2 = p, true
		case slices.Contains(strings.Split(controllers, ","), "memory"):
			return readLimit(fsys, path.Join("sys/fs/cgroup/memory", p, "memory.limit_in_bytes"),
				"sys/fs/cgroup/memory/memory.limit_in_bytes")
		}
	}
	if !hasV2 {
		return 0, errors.New("no memory cgroup in /proc/self/cgroup")
	}
	return readLimit(fsys, path.Join("sys/fs/cgroup", v2, "memory.max"), "sys/fs/cgroup/memory.max")
}

// readLimit reads the limit file name, or root when name does not exist: a
// container usually sees its own cgroup mounted at the root of the tree.
func readLimit(fsys fs.FS, name, root string) (int64, error) {
	b, err := fs.ReadFile(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		name = root
		b, err = fs.ReadFile(fsys, name)
	}
	if err != nil {
		return 0, err
	}
	s := strings.TrimSpace(string(b))
	if s == "max" { // v2 for no limit
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	// v1 says no limit with a number near the int64 maximum; nobody sets a
	// real limit of 4 EiB, so v2 is treated the same.
	if n >= 1<<62 {
		return 0, nil
	}
	return int64(n), nil
}
