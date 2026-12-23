// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Matcher, Silence } from '../api/types';
import { initI18n } from '../i18n';
import { fetchStub, json } from '../test/fetchStub';
import { halves } from './pair';
import { RemoveSilence } from './RemoveSilence';

const m = (name: string, value: string): Matcher => ({ name, value, is_regex: false, is_equal: true });

const silence = (id: string, p: Partial<Silence>): Silence => ({
  source: 'am-prod-1',
  id,
  matchers: [m('cluster', 'prod-1'), m('namespace', 'shop')],
  starts_at: '2026-12-18T14:00:00Z',
  ends_at: '2026-12-18T16:00:00Z',
  created_by: 'alice',
  comment: 'deploy of checkout',
  state: 'active',
  ...p,
});
const own = silence('a', {
  cluster: 'prod-1',
  matchers: [m('cluster', 'prod-1'), m('namespace', 'shop'), m('deployment', 'checkout')],
  pair_id: 'b',
});
const pods = silence('b', {
  cluster: 'prod-1',
  matchers: [m('cluster', 'prod-1'), m('namespace', 'shop'), { ...m('pod', 'checkout-[a-z0-9]+'), is_regex: true }],
  pair_id: 'a',
});

const ownText = 'cluster=prod-1, namespace=shop, deployment=checkout';
const podsText = 'cluster=prod-1, namespace=shop, pod=~checkout-[a-z0-9]+';
const askBoth = `Remove both silences of the deployment checkout, the one for itself and the one for its pods?\n\nCluster: prod-1\n\n${ownText}\n\n${podsText}`;
const askPods = `Remove the silence ${podsText}?\n\nCluster: prod-1`;

type Answer = () => Response | Promise<Response>;
const gone: Answer = () => new Response(null, { status: 204 });
const refused: Answer = () => json(502, { error: 'alertmanager', detail: 'x' });
// The page of a proxy in front of alertdesk, which knows nothing of the silence.
const page =
  (status: number): Answer =>
  () =>
    new Response('<h1>nginx</h1>', { status, headers: { 'Content-Type': 'text/html' } });

let deleted: string[];

// show asks to remove the pair; each DELETE gets the next of answers.
function show(answers: Answer[], silences: ReturnType<typeof halves> = halves(pods, [own, pods])) {
  deleted = [];
  const remove = (id: string) => () => {
    deleted.push(id);
    return (answers[deleted.length - 1] as Answer)();
  };
  fetchStub({
    'DELETE /api/v1/silences/am-prod-1/a': remove('a'),
    'DELETE /api/v1/silences/am-prod-1/b': remove('b'),
  });
  const onClose = vi.fn();
  const onDone = vi.fn();
  render(<RemoveSilence silences={silences} onClose={onClose} onDone={onDone} />);
  return { onClose, onDone };
}

const settle = () => act(() => new Promise((r) => setTimeout(r)));
const click = (name: string) => {
  fireEvent.click(screen.getByRole('button', { name }));
  return settle();
};
const asked = () => document.querySelector('dialog p')?.textContent;

beforeEach(async () => {
  await initI18n('en');
});

test('halves puts the silence of the deployment before that of its pods', () => {
  expect(halves(own, [pods, own])).toEqual([own, pods]);
  expect(halves(pods, [pods, own])).toEqual([own, pods]);
});

test('halves leaves a silence alone when the server names no other half or lists none', () => {
  const alone = { ...own, pair_id: undefined };
  expect(halves(alone, [alone, pods])).toEqual([alone]);
  expect(halves(own, [own])).toEqual([own]);
  // The id of another source is not its half.
  expect(halves(own, [own, { ...pods, source: 'am-prod-2' }])).toEqual([own]);
});

test('RemoveSilence names both silences of a deployment and removes both on one confirmation', async () => {
  const { onClose, onDone } = show([gone, gone]);
  expect(asked()).toBe(askBoth);
  expect(deleted).toEqual([]);
  await click('Remove');
  expect(deleted).toEqual(['a', 'b']);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('RemoveSilence says what is removed and what still mutes, and retries only that', async () => {
  const { onClose, onDone } = show([gone, refused, gone]);
  await click('Remove');
  expect(screen.getByRole('alert').textContent).toBe(
    'The silence of the deployment is removed, that of its pods still mutes.\nAlertmanager refused the request',
  );
  expect(asked()).toBe(askPods);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([0, 0]);
  await click('Remove');
  expect(deleted).toEqual(['a', 'b', 'b']);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('RemoveSilence stops at the first silence that stays, and retries both', async () => {
  const { onDone } = show([refused, gone, gone]);
  await click('Remove');
  expect(deleted).toEqual(['a']);
  expect(screen.getByRole('alert').textContent).toBe(
    'Nothing is removed: both silences still mute.\nAlertmanager refused the request',
  );
  expect(asked()).toBe(askBoth);
  await click('Remove');
  expect(deleted).toEqual(['a', 'a', 'b']);
  expect(onDone).toHaveBeenCalledTimes(1);
});

test('RemoveSilence says that nothing is removed without the right', async () => {
  show([() => json(403, { error: 'silence_forbidden' })]);
  await click('Remove');
  expect(deleted).toEqual(['a']);
  expect(screen.getByRole('alert').textContent).toBe(
    'Nothing is removed: both silences still mute.\n' +
      'You may not silence alerts. The groups in auth.ldap.silence_groups grant it.',
  );
});

// A 503 means that no peer gave an answer: one may still have expired it.
test.each<[string, Answer[], string]>([
  [
    'the deployment',
    [() => json(503, { error: 'alertmanager_unavailable' })],
    'It is not known whether the silence of the deployment is removed. That of its pods still mutes.\nAlertmanager is unavailable',
  ],
  [
    'its pods',
    [gone, () => Promise.reject(new TypeError('Failed to fetch'))],
    'The silence of the deployment is removed. It is not known whether that of its pods is.\nThe request failed.',
  ],
  [
    'the deployment behind a proxy',
    [page(502)],
    'It is not known whether the silence of the deployment is removed. That of its pods still mutes.\nThe request failed.',
  ],
  [
    'its pods behind a proxy',
    [gone, page(503)],
    'The silence of the deployment is removed. It is not known whether that of its pods is.\nThe request failed.',
  ],
])('RemoveSilence claims nothing about %s without an answer', async (_, answers, want) => {
  show(answers);
  await click('Remove');
  expect(screen.getByRole('alert').textContent).toBe(want);
});

test('RemoveSilence takes a half that is gone already for removed', async () => {
  const missing = () => json(404, { error: 'not found' });
  const { onClose, onDone } = show([missing, missing]);
  await click('Remove');
  expect(deleted).toEqual(['a', 'b']);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test.each<[string, ReturnType<typeof halves>, string]>([
  ['a half', [own, pods], 'Nothing is removed: both silences still mute.\nThe request failed.'],
  ['a silence', [own], 'The request failed.'],
])('RemoveSilence does not take %s for gone on the word of a proxy', async (_, silences, want) => {
  const { onClose } = show([page(404)], silences);
  await click('Remove');
  expect(deleted).toEqual(['a']);
  expect(screen.getByRole('alert').textContent).toBe(want);
  expect(onClose).not.toHaveBeenCalled();
});

test('RemoveSilence left half done tells the caller', async () => {
  const { onClose, onDone } = show([gone, refused]);
  await click('Remove');
  await click('Cancel');
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('RemoveSilence left undone tells the caller nothing', async () => {
  const { onClose, onDone } = show([refused]);
  await click('Remove');
  await click('Cancel');
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 0]);
});

// Closed between the two, nobody would learn that the second failed.
test('RemoveSilence stays open while a remove is in flight', async () => {
  let answer: (r: Response) => void = () => undefined;
  const { onClose } = show([gone, () => new Promise<Response>((resolve) => (answer = resolve))]);
  await click('Remove');
  expect(deleted).toEqual(['a', 'b']);
  expect(asked()).toBe(askBoth);
  await click('Cancel');
  const dialog = screen.getByRole<HTMLDialogElement>('dialog');
  expect(fireEvent(dialog, new Event('cancel', { cancelable: true }))).toBe(false);
  expect(onClose).not.toHaveBeenCalled();
  answer(json(502, { error: 'alertmanager' }));
  await settle();
  await click('Cancel');
  expect(onClose).toHaveBeenCalledTimes(1);
});
