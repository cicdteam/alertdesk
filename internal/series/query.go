// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// Package series builds bounded graph queries for an alert's own series.
package series

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/VictoriaMetrics/metricsql"
)

var (
	cmpTail   = regexp.MustCompile(`\s*(>=|<=|==|!=|>|<)\s*([-+0-9.eE]+)\s*$`)
	labelName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
)

// Rule window limits; see check.
const (
	maxRuleWindow  = 24 * time.Hour
	longRuleWindow = time.Hour
)

// ErrRefused is returned, before any query, for a rule whose own windows
// could load the TSDB too much. It is terminal: retrying cannot help.
var ErrRefused = errors.New("graph refused")

// check refuses a rule expression that does not parse, has a subquery
// (explicit or implicit) or reads a range window over 24h or below zero, and
// returns its longest range window.
// step resolves windows given in steps ("[5i]"): pass the step that is sent.
func check(expr string, step time.Duration) (time.Duration, error) {
	e, err := metricsql.Parse(expr)
	if err != nil {
		return 0, fmt.Errorf("%w: rule does not parse", ErrRefused)
	}
	var longest time.Duration
	var refused error
	metricsql.VisitAll(e, func(x metricsql.Expr) {
		if refused != nil {
			return
		}
		// VictoriaMetrics evaluates a rollup of anything but a series selector
		// as a subquery: a rollup function of an expression ("rate(sum(x))"),
		// or a window, offset or @ on one ("sum(x) offset 1d").
		if fe, ok := x.(*metricsql.FuncExpr); ok {
			if i := metricsql.GetRollupArgIdx(fe); i >= 0 && i < len(fe.Args) {
				switch fe.Args[i].(type) {
				case *metricsql.MetricExpr, *metricsql.RollupExpr: // a RollupExpr is checked on its own
				default:
					refused = fmt.Errorf("%w: rule has an implicit subquery (%s of an expression)", ErrRefused, fe.Name)
				}
			}
			return
		}
		re, ok := x.(*metricsql.RollupExpr)
		if !ok {
			return
		}
		if re.ForSubquery() {
			refused = fmt.Errorf("%w: rule has a subquery", ErrRefused)
			return
		}
		if _, sel := re.Expr.(*metricsql.MetricExpr); !sel {
			refused = fmt.Errorf("%w: rule has an implicit subquery (offset, @ or a window on an expression)", ErrRefused)
			return
		}
		// Compare in float milliseconds: a huge window overflows
		// time.Duration, and NaN or a value out of the int64 range has no
		// defined int64 (it differs between CPUs). A negative window
		// ("[1h-300y]") would overflow it too, and a raised step.
		ms := windowMillis(string(re.Window.AppendString(nil)), step.Milliseconds())
		if math.IsNaN(ms) || ms > float64(maxRuleWindow.Milliseconds()) || ms < math.MinInt64 {
			refused = fmt.Errorf("%w: rule reads a window over %s", ErrRefused, maxRuleWindow)
			return
		}
		if ms < 0 {
			refused = fmt.Errorf("%w: rule reads a negative window", ErrRefused)
			return
		}
		w := time.Duration(ms) * time.Millisecond
		longest = max(longest, w)
	})
	return longest, refused
}

// windowPart is one part of a metricsql duration ("1h", "-5m", "1.5i",
// "$__interval"): number and unit.
var windowPart = regexp.MustCompile(`^-?(?:\$__interval|([0-9]+(?:\.[0-9]*)?)((?i:ms|[shdwyi])|m))`)

var unitMillis = map[string]float64{
	"ms": 1, "s": 1e3, "m": 60e3, "h": 3600e3, "d": 86400e3, "w": 7 * 86400e3, "y": 365 * 86400e3,
}

// windowMillis is the window s in milliseconds at step (ms) as
// metricsql.DurationValue computes it, before its conversion to int64. s has
// parsed already, so the only forms are a number of seconds and parts with a
// unit, each part after a negative one negative too.
func windowMillis(s string, step int64) float64 {
	if s == "" {
		return 0
	}
	if c := s[len(s)-1]; c >= '0' && c <= '9' || c == '.' {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f * 1000
		}
	}
	var d float64
	minus := false
	for s != "" {
		m := windowPart.FindStringSubmatch(s)
		if m == nil {
			return math.NaN() // ponytail: a form metricsql added later is refused, not guessed
		}
		s = s[len(m[0]):]
		part := float64(step) // $__interval and "i"
		if m[1] != "" {
			f, _ := strconv.ParseFloat(m[1], 64) // digits and a dot only
			if u := strings.ToLower(m[2]); u != "i" {
				part = unitMillis[u]
			}
			part *= f
		}
		if strings.HasPrefix(m[0], "-") || (minus && part > 0) {
			part = -part
		}
		d += part
		minus = minus || part < 0
	}
	return d
}

// Split cuts a trailing comparison with a number: "X > 0.05" -> ("X", ">", 0.05, true).
// ok is false (left = expr) for any other top-level node, a "bool" comparison,
// a number on the left or a threshold of +Inf, -Inf or NaN (JSON has no such number).
func Split(expr string) (left, op string, threshold float64, ok bool) {
	e, err := metricsql.Parse(expr)
	if err != nil {
		return expr, "", 0, false
	}
	bin, isBin := e.(*metricsql.BinaryOpExpr)
	if !isBin || bin.Bool || !metricsql.IsBinaryOpCmp(bin.Op) {
		return expr, "", 0, false
	}
	num, isNum := bin.Right.(*metricsql.NumberExpr)
	if !isNum || math.IsInf(num.N, 0) || math.IsNaN(num.N) {
		return expr, "", 0, false
	}
	if _, leftNum := bin.Left.(*metricsql.NumberExpr); leftNum {
		return expr, "", 0, false
	}
	text := stripComments(expr) // "x > 1 # page": the number must end the text
	m := cmpTail.FindStringSubmatchIndex(text)
	if m == nil {
		return expr, "", 0, false
	}
	// The regex is only a text cutter; both halves are re-checked against the AST.
	n, err := strconv.ParseFloat(text[m[4]:m[5]], 64)
	if err != nil || n != num.N {
		return expr, "", 0, false
	}
	cut := strings.TrimSpace(text[:m[0]])
	l, err := metricsql.Parse(cut)
	if err != nil || string(l.AppendString(nil)) != string(bin.Left.AppendString(nil)) {
		return expr, "", 0, false
	}
	return cut, text[m[2]:m[3]], n, true
}

// stripComments removes "#" comments (to the end of the line) outside quoted
// strings. Quotes and backslash escapes follow the metricsql lexer; a
// mismatch can only make Split's AST check fail.
func stripComments(s string) string {
	var b strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == '\\' && i+1 < len(s):
			b.WriteByte(c)
			i++
			c = s[i]
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\'' || c == '`'):
			quote = c
		case quote == 0 && c == '#':
			n := strings.IndexByte(s[i:], '\n')
			if n < 0 {
				return b.String()
			}
			i += n
			c = '\n'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Filter keeps only the series with these labels, server-side; invalid label names are dropped.
// Values enter the query only as quoted string literals.
func Filter(left string, lbls map[string]string) string {
	var names []string
	for k := range lbls {
		// inf and nan lex as numbers and break on(...).
		if k != "__name__" && labelName.MatchString(k) && !strings.EqualFold(k, "inf") && !strings.EqualFold(k, "nan") {
			names = append(names, k)
		}
	}
	if len(names) == 0 {
		return left
	}
	if strings.Contains(left, "#") {
		left += "\n" // a trailing comment must not swallow the filter; harmless anywhere else
	}
	sort.Strings(names)
	sel := "vector(1)"
	for _, k := range names {
		sel = "label_replace(" + sel + ", " + strconv.Quote(k) + ", " + quoteValue(lbls[k]) + `, "", "")`
	}
	return "(" + left + ") and on(" + strings.Join(names, ", ") + ") " + sel
}

// quoteValue quotes a label value for the replacement argument of label_replace.
// "$" is doubled because the replacement is a regexp template, and non-ASCII
// is escaped so invalid UTF-8 (U+FFFD after JSON decoding) still lexes.
func quoteValue(v string) string {
	return strconv.QuoteToASCII(strings.ReplaceAll(v, "$", "$$"))
}

// Window is one query_range request.
type Window struct {
	Start time.Time     `json:"start"`
	End   time.Time     `json:"end"`
	Step  time.Duration `json:"step"`
}

func newWindow(start, end time.Time) Window {
	step := time.Duration(math.Ceil(end.Sub(start).Seconds()/500)) * time.Second
	return Window{Start: start, End: end, Step: max(step, 10*time.Second)}
}

// Windows covers [startsAt-30m, end] with end = endsAt+15m (or now if endsAt is zero, never after now);
// a span over 6h becomes [startsAt-30m, startsAt+1h] and [end-1h, end].
// It returns nil when end is not after the start (clock skew).
func Windows(startsAt, endsAt, now time.Time) []Window {
	start := startsAt.Add(-30 * time.Minute)
	end := now
	if !endsAt.IsZero() {
		end = endsAt.Add(15 * time.Minute)
	}
	if end.After(now) {
		end = now
	}
	if !end.After(start) {
		return nil
	}
	if end.Sub(start) <= 6*time.Hour {
		return []Window{newWindow(start, end)}
	}
	return []Window{newWindow(start, startsAt.Add(time.Hour)), newWindow(end.Add(-time.Hour), end)}
}

// labelsKey is the sort key of a series: its sorted labels as {a="1", b="2"}.
func labelsKey(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + strconv.Quote(l[k])
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
