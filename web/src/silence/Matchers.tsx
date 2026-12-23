// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useTranslation } from 'react-i18next';
import type { Matcher } from '../api/types';
import { LabelPair } from '../components/Text';

// matcherOp is the operator of m the way Alertmanager writes it: =, =~ for
// a regex, != and !~ for the negated ones.
const matcherOp = (m: Matcher) => (m.is_regex ? (m.is_equal ? '=~' : '!~') : m.is_equal ? '=' : '!=');

// matcherText is m the way Alertmanager writes it, e.g. name=~value.
export function matcherText(m: Matcher): string {
  return `${m.name}${matcherOp(m)}${m.value}`;
}

// ponytail: Go's RE2 syntax JS lacks, flag groups and (?P<name>), is
// rewritten before JS compiles it; any other difference reaches the server,
// whose preview refuses it.
const jsRegex = (v: string) =>
  v
    .replace(/\(\?[imsU-]+\)/g, '')
    .replace(/\(\?[imsU-]+:/g, '(?:')
    .replace(/\(\?P</g, '(?<');

const compiles = (v: string) => {
  try {
    new RegExp('^(?:' + jsRegex(v) + ')$');
    return true;
  } catch {
    return false;
  }
};

// hasExact tells whether one of ms is an equality with a value.
export const hasExact = (ms: Matcher[]) => ms.some((m) => m.is_equal && !m.is_regex && m.value !== '');

// validMatchers tells whether the server takes ms, by the rules of
// internal/silence/rules.go Validate: 1-30 matchers, names of letters, digits
// and _, values up to 1024 bytes, regexes that compile, and at least one
// equality with a value. The regexes of a stored silence do: Alertmanager
// compiled them, in Go, and JS may not read them.
export function validMatchers(ms: Matcher[], stored = false): boolean {
  return (
    ms.length >= 1 &&
    ms.length <= 30 &&
    ms.every(
      (m) =>
        /^[a-zA-Z_][a-zA-Z0-9_]*$/.test(m.name) &&
        new TextEncoder().encode(m.value).length <= 1024 &&
        (stored || !m.is_regex || compiles(m.value)),
    ) &&
    hasExact(ms)
  );
}

// Chips lists matchers as chips; a row still without a name is none yet.
export function Chips({ matchers }: { matchers: Matcher[] }) {
  return (
    <ul className="labels">
      {matchers
        .filter((m) => m.name !== '')
        .map((m, i) => (
          <li key={i} className="chip text">
            <LabelPair name={m.name} op={matcherOp(m)} value={m.value} />
          </li>
        ))}
    </ul>
  );
}

// MatcherEditor edits matchers row by row: name, value, regex and equal.
export function MatcherEditor({ matchers, onChange }: { matchers: Matcher[]; onChange: (ms: Matcher[]) => void }) {
  const { t } = useTranslation();
  const set = (i: number, patch: Partial<Matcher>) =>
    onChange(matchers.map((m, j) => (j === i ? { ...m, ...patch } : m)));
  return (
    <>
      <ul className="matchers">
        {matchers.map((m, i) => (
          <li key={i} className="line">
            <input aria-label={t('silence.name')} value={m.name} onChange={(e) => set(i, { name: e.target.value })} />
            <input
              aria-label={t('silence.value')}
              value={m.value}
              onChange={(e) => set(i, { value: e.target.value })}
            />
            <label>
              <input type="checkbox" checked={m.is_regex} onChange={(e) => set(i, { is_regex: e.target.checked })} />
              {t('silence.regex')}
            </label>
            <label>
              <input type="checkbox" checked={m.is_equal} onChange={(e) => set(i, { is_equal: e.target.checked })} />
              {t('silence.equal')}
            </label>
            <button
              type="button"
              aria-label={t('silence.removeMatcher')}
              onClick={() => onChange(matchers.filter((_, j) => j !== i))}
            >
              -
            </button>
          </li>
        ))}
      </ul>
      <button
        type="button"
        onClick={() => onChange([...matchers, { name: '', value: '', is_regex: false, is_equal: true }])}
      >
        {t('silence.addMatcher')}
      </button>
    </>
  );
}
