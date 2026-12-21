// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { expect, test } from 'vitest';
import en from './en.json';
import ru from './ru.json';

const plural = /_(zero|one|two|few|many|other)$/;

function flatten(obj: object, prefix = ''): string[] {
  return Object.entries(obj).flatMap(([k, v]) =>
    typeof v === 'object' && v !== null ? flatten(v as object, `${prefix}${k}.`) : [prefix + k],
  );
}

function bases(keys: string[]): string[] {
  return [...new Set(keys.map((k) => k.replace(plural, '')))].sort();
}

test('en.json and ru.json have the same keys', () => {
  const enKeys = flatten(en);
  const ruKeys = flatten(ru);
  expect(bases(ruKeys)).toEqual(bases(enKeys));
  // Plural forms differ per language; each plural key needs _other in both.
  const pluralBases = new Set([...enKeys, ...ruKeys].filter((k) => plural.test(k)).map((k) => k.replace(plural, '')));
  for (const base of pluralBases) {
    expect(enKeys).toContain(`${base}_other`);
    expect(ruKeys).toContain(`${base}_other`);
  }
});

// A number and its unit stay on one line ("за 1 ч", "{{min}} мин"): no plain
// space between them, in any text.
test('no text breaks a number from its unit', () => {
  const unit = /(\d|\{\{(count|min|n)\}\}) (ч|мин|минут\p{L}*|с|сек\p{L}*|д\.|дн\p{L}*|дней|час\p{L}*|h|min|s|d|days?|minutes?|hours?)(?!\p{L})/u;
  const texts = (obj: object, prefix = ''): [string, string][] =>
    Object.entries(obj).flatMap(([k, v]) =>
      typeof v === 'object' && v !== null ? texts(v as object, `${prefix}${k}.`) : [[prefix + k, String(v)]],
    );
  const broken = [...texts(en), ...texts(ru)].filter(([, v]) => unit.test(v));
  expect(broken).toEqual([]);
});
