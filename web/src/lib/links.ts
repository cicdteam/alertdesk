// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// safeNext returns next when it is a path on this site, else "/". A path
// that starts with // or /\ names another host; the URL parser drops tabs and
// newlines, so "/\t/x" would become "//x" too.
export function safeNext(next: string | null): string {
  return next !== null && /^\/(?![/\\])/.test(next) && !/[\t\n\r]/.test(next) ? next : '/';
}

// safeHref returns url, as parsed, when it is an absolute http or https URL,
// else undefined: no javascript:, data: or relative links.
export function safeHref(url: string | undefined): string | undefined {
  if (url === undefined) {
    return undefined;
  }
  try {
    const u = new URL(url);
    return u.protocol === 'http:' || u.protocol === 'https:' ? u.href : undefined;
  } catch {
    return undefined; // not an absolute URL
  }
}
