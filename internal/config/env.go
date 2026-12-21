// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package config

import (
	"fmt"
	"os"
	"regexp"

	"gopkg.in/yaml.v3"
)

var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// expandEnv replaces ${VAR} references in string scalars of the parsed YAML
// tree. Expansion happens after parsing, so values containing YAML syntax
// ("#", ":", newlines) stay verbatim and cannot add keys. An unset or empty
// variable is an error.
func expandEnv(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode && n.Tag == "!!str" && envRef.MatchString(n.Value) {
		var missing string
		out := envRef.ReplaceAllStringFunc(n.Value, func(m string) string {
			name := envRef.FindStringSubmatch(m)[1]
			v := os.Getenv(name)
			if v == "" && missing == "" {
				missing = name
			}
			return v
		})
		if missing != "" {
			return fmt.Errorf("line %d: environment variable %s is unset or empty", n.Line, missing)
		}
		n.Value = out
		n.Tag = "!!str"
		n.Style = yaml.DoubleQuotedStyle
	}
	for _, c := range n.Content {
		if err := expandEnv(c); err != nil {
			return err
		}
	}
	return nil
}
