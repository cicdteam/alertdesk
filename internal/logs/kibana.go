// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package logs

import (
	"net/url"
	"strings"
	"time"
)

var risonEscaper = strings.NewReplacer("!", "!!", "'", "!'")

// KibanaLink fills {from} {to} {query} in tmpl with rison-quoted, URL-escaped
// values. It returns "" for an empty template.
func KibanaLink(tmpl string, from, to time.Time, kql string) string {
	if tmpl == "" {
		return ""
	}
	quote := func(s string) string {
		return strings.ReplaceAll(url.QueryEscape("'"+risonEscaper.Replace(s)+"'"), "+", "%20")
	}
	return strings.NewReplacer(
		"{from}", quote(from.UTC().Format(time.RFC3339)),
		"{to}", quote(to.UTC().Format(time.RFC3339)),
		"{query}", quote(kql),
	).Replace(tmpl)
}

var kqlEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)

func kqlQuote(s string) string { return `"` + kqlEscaper.Replace(s) + `"` }

// kqlTerm renders field:"v" or field:("a" or "b").
func kqlTerm(field string, values ...string) string {
	q := make([]string, len(values))
	for i, v := range values {
		q[i] = kqlQuote(v)
	}
	if len(q) == 1 {
		return field + ":" + q[0]
	}
	return field + ":(" + strings.Join(q, " or ") + ")"
}
