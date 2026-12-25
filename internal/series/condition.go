// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/VictoriaMetrics/metricsql"

	"github.com/cicdteam/alertdesk/internal/prom"
)

// condition is the comparison of a rule that its graph draws: left against
// threshold, or against right when it is not "". Without an op, left is the
// whole rule. Each side is filtered by the alert's labels that it has.
type condition struct {
	left, op, right         string
	threshold               float64
	more                    bool // the rule has other conditions too
	leftLabels, rightLabels map[string]string
	match                   *metricsql.ModifierExpr // how the sides are matched; nil for a scalar right
}

// conditionOf finds the comparison of expr: its top node, or the first of
// those joined by "and" and "unless", whose left side alone has a value.
// lbls are the labels of the alert's series.
func conditionOf(expr string, lbls map[string]string) condition {
	whole := condition{left: expr, leftLabels: lbls}
	if left, op, th, ok := Split(expr); ok { // the rule's own text
		return condition{left: left, op: op, threshold: th, leftLabels: lbls}
	}
	e, err := metricsql.Parse(expr)
	if err != nil || !plainNames(e) {
		return whole
	}
	more := false
	b, isBin := e.(*metricsql.BinaryOpExpr)
	for isBin && slices.Contains([]string{"and", "unless", "if", "ifnot"}, strings.ToLower(b.Op)) {
		more, e = true, b.Left
		b, isBin = e.(*metricsql.BinaryOpExpr)
	}
	if left, op, th, ok := Split(text(e)); ok {
		return condition{left: left, op: op, threshold: th, more: more, leftLabels: lbls}
	}
	if !isBin || b.Bool || !metricsql.IsBinaryOpCmp(b.Op) || isScalar(b.Left) {
		return whole
	}
	if _, num := b.Right.(*metricsql.NumberExpr); num {
		return whole // +Inf, -Inf or NaN: see Split
	}
	c := condition{left: text(b.Left), op: b.Op, right: text(b.Right), more: more}
	c.leftLabels, c.rightLabels = sides(b, lbls)
	c.match = &b.GroupModifier
	if isScalar(b.Right) {
		c.rightLabels, c.match = nil, nil
	}
	return c
}

func text(e metricsql.Expr) string { return string(e.AppendString(nil)) }

// sides are the labels of lbls, a result of b, that its left and its right
// side have: a group_left copies the labels it names from the right side, and
// the right side has those that both are matched on. group_right mirrors it.
func sides(b *metricsql.BinaryOpExpr, lbls map[string]string) (left, right map[string]string) {
	copied := func(k, _ string) bool { return slices.Contains(b.JoinModifier.Args, k) }
	many := maps.Clone(lbls)
	maps.DeleteFunc(many, copied)
	matched := maps.Clone(many)
	on := strings.EqualFold(b.GroupModifier.Op, "on")
	maps.DeleteFunc(matched, func(k, _ string) bool { return slices.Contains(b.GroupModifier.Args, k) != on })
	if strings.EqualFold(b.JoinModifier.Op, "group_right") {
		return matched, many
	}
	return many, matched
}

// paired reports whether the rule compares every one of left with right: they
// agree in each label that m matches on.
func paired(m *metricsql.ModifierExpr, left []prom.Series, right prom.Series) bool {
	if m == nil {
		return true
	}
	on := strings.EqualFold(m.Op, "on")
	return !slices.ContainsFunc(left, func(s prom.Series) bool {
		differ := func(a, b map[string]string) bool {
			for k, v := range a {
				if slices.Contains(m.Args, k) == on && (on || k != "__name__") && b[k] != v {
					return true
				}
			}
			return false
		}
		return differ(s.Labels, right.Labels) || differ(right.Labels, s.Labels)
	})
}

// isScalar tells a value without labels, which PromQL lets no "and" filter.
func isScalar(e metricsql.Expr) bool {
	switch x := e.(type) {
	case *metricsql.NumberExpr, *metricsql.DurationExpr:
		return true
	case *metricsql.FuncExpr:
		return slices.Contains([]string{"time", "scalar", "pi", "now", "start", "end", "step"}, strings.ToLower(x.Name))
	case *metricsql.BinaryOpExpr:
		return isScalar(x.Left) && isScalar(x.Right)
	}
	return false
}

var plainName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// plainNames reports whether every metric and label name of e is one that
// needs no quotes: metricsql writes {"a.b"} as a.b, which PromQL cannot read,
// and so the names in by(), on() and the like.
func plainNames(e metricsql.Expr) bool {
	plain := true
	metricsql.VisitAll(e, func(x metricsql.Expr) {
		var names []string
		switch x := x.(type) {
		case *metricsql.MetricExpr:
			for _, f := range slices.Concat(x.LabelFilterss...) {
				names = append(names, f.Label)
				if f.Label == "__name__" && !f.IsRegexp && !f.IsNegative {
					names = append(names, f.Value)
				}
			}
		case *metricsql.AggrFuncExpr:
			names = x.Modifier.Args
		case *metricsql.BinaryOpExpr:
			names = slices.Concat(x.GroupModifier.Args, x.JoinModifier.Args)
		}
		plain = plain && !slices.ContainsFunc(names, func(n string) bool { return !plainName.MatchString(n) })
	})
	return plain
}
