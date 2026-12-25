// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package series

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/VictoriaMetrics/metricsql"
)

// condition is the comparison of a rule that its graph draws: left against
// threshold, or against right when it is not "". Without an op, left is the
// whole rule. Each side is filtered by the alert's labels that it has.
type condition struct {
	left, op, right         string
	threshold               float64
	more                    bool // the rule has other conditions too
	leftLabels, rightLabels map[string]string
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
	if isScalar(b.Right) {
		c.rightLabels = nil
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

// isScalar tells a value without labels, which PromQL lets no "and" filter.
func isScalar(e metricsql.Expr) bool {
	switch x := e.(type) {
	case *metricsql.NumberExpr:
		return true
	case *metricsql.FuncExpr:
		return slices.Contains([]string{"time", "scalar", "pi", "now"}, strings.ToLower(x.Name))
	case *metricsql.BinaryOpExpr:
		return isScalar(x.Left) && isScalar(x.Right)
	}
	return false
}

var plainName = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)

// plainNames reports whether every metric and label name of e is one that
// needs no quotes: metricsql writes {"a.b"} as a.b, which PromQL cannot read.
func plainNames(e metricsql.Expr) bool {
	plain := true
	metricsql.VisitAll(e, func(x metricsql.Expr) {
		m, ok := x.(*metricsql.MetricExpr)
		if !ok {
			return
		}
		for _, f := range slices.Concat(m.LabelFilterss...) {
			isMetric := f.Label == "__name__" && !f.IsRegexp && !f.IsNegative
			plain = plain && plainName.MatchString(f.Label) && (!isMetric || plainName.MatchString(f.Value))
		}
	})
	return plain
}
