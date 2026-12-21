// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package api_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// listed are the only kinds the client lists; everything else is read by get.
var listed = []string{"pods", "events", "replicasets", "controllerrevisions", "endpointslices"}

// TestRBACIsReadOnly guards the shipped roles: alertdesk only reads, and lists
// only what it must.
func TestRBACIsReadOnly(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/kubernetes/rbac.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	clusterRoles := 0
	for {
		var doc struct {
			Kind  string `yaml:"kind"`
			Rules []struct {
				APIGroups       []string `yaml:"apiGroups"`
				Resources       []string `yaml:"resources"`
				Verbs           []string `yaml:"verbs"`
				NonResourceURLs []string `yaml:"nonResourceURLs"`
			} `yaml:"rules"`
		}
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if doc.Kind != "ClusterRole" && doc.Kind != "Role" {
			continue
		}
		if doc.Kind == "ClusterRole" {
			clusterRoles++
		}
		for _, r := range doc.Rules {
			if slices.Contains(r.APIGroups, "*") || slices.Contains(r.Resources, "*") || len(r.NonResourceURLs) > 0 {
				t.Errorf("%s rule %+v uses a wildcard or nonResourceURLs", doc.Kind, r)
			}
			for _, v := range r.Verbs {
				if v != "get" && v != "list" {
					t.Errorf("%s verb %q is not read-only (resources %v)", doc.Kind, v, r.Resources)
				}
			}
			for _, res := range r.Resources {
				if slices.Contains([]string{"secrets", "pods/exec", "nodes/proxy"}, res) {
					t.Errorf("%s resource %q must not be granted", doc.Kind, res)
				}
				if slices.Contains(r.Verbs, "list") && !slices.Contains(listed, res) {
					t.Errorf("%s grants list on %q, which alertdesk only gets", doc.Kind, res)
				}
			}
		}
	}
	if clusterRoles != 1 {
		t.Errorf("ClusterRoles = %d, want 1", clusterRoles)
	}
}
