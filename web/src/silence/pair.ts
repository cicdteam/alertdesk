// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Matcher, Settings, Silence } from '../api/types';
import { goDuration } from '../lib/format';

// deploymentOf is the deployment that matchers name.
export const deploymentOf = (ms: Matcher[]) => ms.find((m) => m.name === 'deployment')?.value;

// halves is what to remove or extend for s, one of all: s alone, or both
// silences of a deployment where the server names the other half of s
// (pair_id), the deployment's own before that of its pods.
export function halves(s: Silence, all: Silence[]): [Silence, ...Silence[]] {
  const other = s.pair_id && all.find((x) => x.source === s.source && x.id === s.pair_id);
  if (!other) {
    return [s];
  }
  return deploymentOf(s.matchers) ? [s, other] : [other, s];
}

// asListed is what to extend, as halves gave it, as a newer list all has it. A
// silence edited in Alertmanager may keep its id and end later: extended from
// the end it had, it would end sooner than it does now.
export function asListed([first, ...rest]: [Silence, ...Silence[]], all: Silence[]): [Silence, ...Silence[]] {
  const listed = (s: Silence) => all.find((x) => x.source === s.source && x.id === s.id) ?? s;
  return [listed(first), ...rest.map(listed)];
}

// whereText names the cluster of s, or its source when it may mute in several.
export const whereText = (s: Silence, t: TFunction) =>
  s.cluster ? t('silence.ofCluster', { name: s.cluster }) : t('silence.ofSource', { name: s.source });

// longestSilence is the longest silence the server takes, in ms. An older
// replica does not tell it during a rolling update: the default then, since
// the server checks the length anyway.
export const longestSilence = (settings: Settings) => goDuration(settings.max_silence ?? '168h');

// earliestEnd is the earliest end at now that shortens none of silences: none
// sooner than in a minute, as the server says, and in the whole minutes of the
// field.
export const earliestEnd = (silences: Silence[], now: number) =>
  Math.ceil(Math.max(now + 60_000, ...silences.map((s) => Date.parse(s.ends_at))) / 60_000) * 60_000;
