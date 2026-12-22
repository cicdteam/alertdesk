// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';

// formatTime is HH:MM (HH:MM:SS with seconds) for a time today, with a
// short date before it otherwise (and the year when it is not this one), in
// the browser's time zone and the active language.
export function formatTime(iso: string, now = new Date(), seconds = false): string {
  const d = new Date(iso);
  const today = d.toDateString() === now.toDateString();
  return new Intl.DateTimeFormat(i18n.language, {
    ...(!today && { day: 'numeric', month: 'short' }),
    ...(d.getFullYear() !== now.getFullYear() && { year: 'numeric' }),
    hour: '2-digit',
    minute: '2-digit',
    ...(seconds && { second: '2-digit' }),
    hourCycle: 'h23',
  }).format(d);
}

// formatStamp is iso for a text that is read elsewhere and later, such as in
// a chat: always dated (with the year when it is not this one) and with the
// time zone.
export function formatStamp(iso: string): string {
  const d = new Date(iso);
  return new Intl.DateTimeFormat(i18n.language, {
    day: 'numeric',
    month: 'short',
    ...(d.getFullYear() !== new Date().getFullYear() && { year: 'numeric' }),
    hour: '2-digit',
    minute: '2-digit',
    hourCycle: 'h23',
    timeZoneName: 'short',
  }).format(d);
}

const units = [
  ['days', 86_400],
  ['hours', 3600],
  ['minutes', 60],
  ['seconds', 1],
] as const;

// formatDuration is ms in its two largest units ("1h 30m"), down to seconds.
// A number keeps its unit on its line ("8 мин 34 с" breaks only after мин).
export function formatDuration(ms: number): string {
  let s = Math.max(0, Math.floor(ms / 1000)) || 0; // NaN, as of an invalid time, is 0
  const values = units.map(([unit, size]) => {
    const v = Math.floor(s / size);
    s -= v * size;
    return [unit, v] as const;
  });
  const first = values.findIndex(([, v]) => v > 0);
  const i = first < 0 ? values.length - 1 : first;
  // Zero units are left out, so under a minute must show its seconds even at 0.
  return new Intl.DurationFormat(i18n.language, {
    style: 'narrow',
    secondsDisplay: i === values.length - 1 ? 'always' : 'auto',
  })
    .format(Object.fromEntries(values.slice(i, i + 2)))
    .replace(/(\d) (?=\p{L})/gu, '$1\u00a0');
}

// since is the time from iso until now.
export function since(iso: string, now = new Date()): string {
  return formatDuration(now.getTime() - Date.parse(iso));
}

const goUnits: Record<string, number> = { h: 3600e3, m: 60e3, s: 1e3, ms: 1 };

// goDuration reads a duration as Go prints it ("1h30m", "168h") into ms;
// units below a millisecond count as nothing.
export function goDuration(s: string): number {
  let ms = 0;
  for (const [, n, unit] of s.matchAll(/([\d.]+)(ms|h|m|s)/g)) {
    ms += Number(n) * (goUnits[unit ?? ''] ?? 0);
  }
  return ms;
}
