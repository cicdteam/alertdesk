// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package config

import (
	"fmt"
	"regexp"
	"strconv"
)

// matcherSyntax is Alertmanager's matcher form: name, operator, quoted value.
var matcherSyntax = regexp.MustCompile(`^\s*([a-zA-Z_][a-zA-Z0-9_]*)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"\s*$`)

// Policy is a rule that applies an action to alerts whose labels match all Matchers.
type Policy struct {
	Matchers []string `yaml:"matchers"` // Alertmanager syntax: name="v", !=, =~, !~
	Snapshot string   `yaml:"snapshot"` // only "skip"

	parsed []matcher // filled by Load; see compile
}

type matcher struct {
	name  string
	op    string
	value string
	re    *regexp.Regexp // set for =~ and !~, anchored like Alertmanager
}

// compile parses Matchers into the form Matches uses. Errors never repeat the
// matcher text beyond its index.
func (p *Policy) compile() error {
	parsed := make([]matcher, 0, len(p.Matchers))
	for i, raw := range p.Matchers {
		m := matcherSyntax.FindStringSubmatch(raw)
		if m == nil {
			return fmt.Errorf("matchers[%d]: want name=\"value\" (operators =, !=, =~, !~)", i)
		}
		v, err := strconv.Unquote(`"` + m[3] + `"`)
		if err != nil {
			return fmt.Errorf("matchers[%d]: invalid quoted value", i)
		}
		mt := matcher{name: m[1], op: m[2], value: v}
		if mt.op == "=~" || mt.op == "!~" {
			if mt.re, err = regexp.Compile("^(?:" + v + ")$"); err != nil {
				return fmt.Errorf("matchers[%d]: invalid regex", i)
			}
		}
		parsed = append(parsed, mt)
	}
	p.parsed = parsed
	return nil
}

// Matches reports whether labels satisfy every matcher. A missing label counts
// as the empty string. A Policy that was not compiled by Load matches nothing.
func (p Policy) Matches(labels map[string]string) bool {
	if len(p.parsed) == 0 || len(p.parsed) != len(p.Matchers) {
		return false
	}
	for _, m := range p.parsed {
		v := labels[m.name]
		var ok bool
		switch m.op {
		case "=":
			ok = v == m.value
		case "!=":
			ok = v != m.value
		case "=~":
			ok = m.re.MatchString(v)
		case "!~":
			ok = !m.re.MatchString(v)
		}
		if !ok {
			return false
		}
	}
	return true
}
