// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package main

import (
	"testing"
	"testing/fstest"
)

func TestCgroupMemoryLimit(t *testing.T) {
	const scope = "/system.slice/docker-abc.scope"
	tests := []struct {
		name    string
		files   map[string]string
		want    int64
		wantErr bool
	}{
		{
			// docker --cgroupns host: only the own path holds the limit.
			name: "v2 own path",
			files: map[string]string{
				"proc/self/cgroup": "0::" + scope + "\n",
				"sys/fs/cgroup/system.slice/docker-abc.scope/memory.max": "536870912\n",
			},
			want: 536870912,
		},
		{
			name: "v2 own path wins over the root",
			files: map[string]string{
				"proc/self/cgroup": "0::" + scope + "\n",
				"sys/fs/cgroup/system.slice/docker-abc.scope/memory.max": "536870912\n",
				"sys/fs/cgroup/memory.max":                               "1073741824\n",
			},
			want: 536870912,
		},
		{
			// Private cgroup namespace: the container's cgroup is the root.
			name: "v2 private namespace",
			files: map[string]string{
				"proc/self/cgroup":         "0::/\n",
				"sys/fs/cgroup/memory.max": "536870912\n",
			},
			want: 536870912,
		},
		{
			name: "v2 root fallback",
			files: map[string]string{
				"proc/self/cgroup":         "0::/kubepods/pod1/abc\n",
				"sys/fs/cgroup/memory.max": "536870912\n",
			},
			want: 536870912,
		},
		{
			name: "v2 max",
			files: map[string]string{
				"proc/self/cgroup":         "0::/\n",
				"sys/fs/cgroup/memory.max": "max\n",
			},
		},
		{
			name: "v1 combined controllers",
			files: map[string]string{
				"proc/self/cgroup": "12:pids:/docker/abc\n9:cpu,memory:/docker/abc\n1:name=systemd:/docker/abc\n",
				"sys/fs/cgroup/memory/docker/abc/memory.limit_in_bytes": "268435456\n",
				"sys/fs/cgroup/memory/memory.limit_in_bytes":            "1073741824\n",
			},
			want: 268435456,
		},
		{
			// The container sees its own cgroup mounted as the root.
			name: "v1 root fallback",
			files: map[string]string{
				"proc/self/cgroup":                           "9:memory:/kubepods/burstable/pod1/abc\n",
				"sys/fs/cgroup/memory/memory.limit_in_bytes": "268435456\n",
			},
			want: 268435456,
		},
		{
			name: "v1 huge value is no limit",
			files: map[string]string{
				"proc/self/cgroup":                           "9:memory:/\n",
				"sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
			},
		},
		{
			// Hybrid: the memory controller is on v1, the v2 tree has none.
			name: "hybrid takes v1",
			files: map[string]string{
				"proc/self/cgroup": "0::/user.slice\n9:memory:/user.slice\n",
				"sys/fs/cgroup/memory/user.slice/memory.limit_in_bytes": "268435456\n",
			},
			want: 268435456,
		},
		{
			name:    "no proc file",
			files:   map[string]string{"sys/fs/cgroup/memory.max": "536870912\n"},
			wantErr: true,
		},
		{
			name:    "v2 no limit file",
			files:   map[string]string{"proc/self/cgroup": "0::" + scope + "\n"},
			wantErr: true,
		},
		{
			name:    "v1 no limit file",
			files:   map[string]string{"proc/self/cgroup": "9:memory:/docker/abc\n"},
			wantErr: true,
		},
		{
			name:    "no memory cgroup",
			files:   map[string]string{"proc/self/cgroup": "12:pids:/docker/abc\ngarbage\n"},
			wantErr: true,
		},
		{
			name: "garbage limit",
			files: map[string]string{
				"proc/self/cgroup":         "0::/\n",
				"sys/fs/cgroup/memory.max": "lots\n",
			},
			wantErr: true,
		},
		{
			name: "negative limit",
			files: map[string]string{
				"proc/self/cgroup":                           "9:memory:/\n",
				"sys/fs/cgroup/memory/memory.limit_in_bytes": "-1\n",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fsys := fstest.MapFS{}
			for name, data := range tt.files {
				fsys[name] = &fstest.MapFile{Data: []byte(data)}
			}
			got, err := cgroupMemoryLimit(fsys)
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("cgroupMemoryLimit() = %d, %v, want %d, error %v", got, err, tt.want, tt.wantErr)
			}
		})
	}
}
