// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

package logs

import (
	"net/url"
	"strings"
	"testing"
)

func TestKibanaLinkEscapes(t *testing.T) {
	tmpl := "https://k/app/discover#/?_g=(time:(from:{from},to:{to}))&_a=(query:(language:kuery,query:{query}))"
	link := KibanaLink(tmpl, t0, t1, `ns:"a'b!" and x`)
	i := strings.LastIndex(link, "query:")
	if i < 0 {
		t.Fatalf("link = %q", link)
	}
	rest := link[i+len("query:"):]
	q := strings.TrimSuffix(strings.TrimSuffix(rest, ")"), ")")
	if strings.ContainsAny(q, " &#") {
		t.Errorf("raw special character in %q", q)
	}
	got, err := url.QueryUnescape(q)
	if err != nil {
		t.Fatal(err)
	}
	if want := `'ns:"a!'b!!" and x'`; got != want {
		t.Errorf("query = %q, want %q", got, want)
	}
	if !strings.Contains(link, "from:%272026-12-17T13%3A40%3A00Z%27") {
		t.Errorf("from not quoted in %q", link)
	}
	if got := KibanaLink("", t0, t1, "x"); got != "" {
		t.Errorf("empty template = %q", got)
	}
}
