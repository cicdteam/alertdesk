// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import type { Summary } from '../api/types';
import { formatDuration } from './format';
import { noTargetText } from './reasons';

const hourMs = 3_600_000;

// tag is the text after the last ":" of image, the whole image without one.
function tag(image: string): string {
  return image.slice(image.lastIndexOf(':') + 1);
}

// crashParts are the restarts of h by reason, then its exit code; none
// without restarts.
export function crashParts(h: Summary, t: TFunction): string[] {
  const restarts = h.restarts ?? 0;
  if (restarts <= 0) {
    return [];
  }
  const reasons = Object.entries(h.reasons ?? {})
    .sort(([a, x], [b, y]) => y - x || (a < b ? -1 : 1))
    .map(([r]) => r);
  const facts = [
    reasons.length === 1
      ? t('hint.reason', { reason: reasons[0], restarts })
      : t('hint.restarts', { count: restarts }) + (reasons.length ? `: ${reasons.join(', ')}` : ''),
  ];
  if (h.exit_code !== undefined) {
    facts.push(t('hint.exit', { code: h.exit_code }));
  }
  return facts;
}

// Deploy is a rollout near the start of an alert: how long before it (or
// after it) and the image change, "1.42 -> 1.43", when the summary has one.
export type Deploy = { time: string; before: boolean; change?: string };

// deployNear is the rollout of h within an hour before startsAt, or any time
// after it; undefined for none.
export function deployNear(h: Summary, startsAt: string): Deploy | undefined {
  const before = h.rollout_at ? Date.parse(startsAt) - Date.parse(h.rollout_at) : NaN;
  if (!(before <= hourMs)) {
    return undefined;
  }
  const [from, to] = h.images ?? [];
  return {
    // Whole minutes, at least one: the rule saw the start no more exactly.
    time: formatDuration(Math.max(1, Math.round(Math.abs(before) / 60_000)) * 60_000),
    before: before >= 0,
    ...(from !== undefined && to !== undefined && { change: `${tag(from)} -> ${tag(to)}` }),
  };
}

// hintTitle is the reason for no target of h as Go gave it, for the title of
// a hint that has no words for it; undefined otherwise.
export function hintTitle(h: Summary | undefined, t: TFunction): string | undefined {
  return h?.no_target ? noTargetText(h.no_target, t).raw : undefined;
}

// hintParts phrases the snapshot hint of an alert that started at startsAt,
// one fact per part; the UI joins them with " | ". It tells what explains the
// alert: the memory limit only of a container killed (137 is SIGKILL, mostly
// the OOM killer), a deploy only when there was one (the card says when not).
export function hintParts(h: Summary | undefined, startsAt: string, t: TFunction): string[] {
  if (!h) {
    return [];
  }
  if (h.no_target) {
    return [noTargetText(h.no_target, t).text];
  }
  const parts: string[] = [];
  const pods = h.pods ?? 0;
  const crash = crashParts(h, t);
  const killed = h.exit_code === 137 || 'OOMKilled' in (h.reasons ?? {});
  if (crash.length) {
    parts.push([...crash, ...(h.limit && killed ? [t('hint.limit', { limit: h.limit })] : [])].join(', '));
  } else if (h.waiting) {
    parts.push(t('hint.waiting', { reason: h.waiting.reason }));
  } else if (h.more_pods) {
    // The pods past the cut went unseen: no claim about them.
    parts.push(t('hint.firstPods'));
  } else if (pods > 0) {
    parts.push(t('hint.noRestarts'));
  }

  const d = deployNear(h, startsAt);
  if (d) {
    parts.push(
      t(d.before ? 'hint.deployBefore' : 'hint.deployAfter', { time: d.time }) + (d.change ? ` (${d.change})` : ''),
    );
  }

  if (h.endpoints && h.endpoints.ready < h.endpoints.total) {
    parts.push(t('hint.endpoints', { ready: h.endpoints.ready, total: h.endpoints.total }));
  }
  if (h.node_conditions?.length) {
    parts.push(t('hint.node', { conditions: h.node_conditions.join(', ') }));
  }
  return parts;
}
