// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// url matches a URL up to whitespace, without the punctuation it ends with:
// "(see https://example.com/r)." has https://example.com/r.
const url = /https?:\/\/\S*[^\s.,;:!?)\]]/.source;
export const urls = new RegExp(`(${url})`);

// marks matches **bold** and `code`, all the markup that is read in the texts
// of rules, and a URL, so that no mark is found inside one. As in Markdown,
// bold has no spaces just inside its asterisks: "2 ** 3 ** 4" is a formula.
export const marks = new RegExp(`(${url}|\\*\\*(?=\\S)[^*\\n]+(?<=\\S)\\*\\*|\`[^\`\\n]+\`)`);

// inner is what the match p of marks shows.
export const inner = (p: string) => (p.startsWith('`') ? p.slice(1, -1) : p.startsWith('*') ? p.slice(2, -2) : p);

// plain is the text of a rule without its marks, for a title.
export function plain(text: string): string {
  // split with a group: odd items are the matches.
  return text
    .split(marks)
    .map((p, i) => (i % 2 ? inner(p) : p))
    .join('');
}
