// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, fireEvent, render, screen, within } from '@testing-library/react';
import type { ReactNode } from 'react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import type { Matcher, PresetsResponse, PreviewResponse, Silence } from '../api/types';
import { initI18n } from '../i18n';
import { SessionGate, SessionProvider } from '../session';
import { makeAlert } from '../test/alert';
import { fetchStub, json, signedIn } from '../test/fetchStub';
import { validMatchers } from './Matchers';
import { SilenceDialog } from './SilenceDialog';

const m = (name: string, value: string): Matcher => ({ name, value, is_regex: false, is_equal: true });

const alertMatchers = [
  m('alertname', 'KubePodCrashLooping'),
  m('cluster', 'prod-1'),
  m('namespace', 'shop'),
  m('pod', 'checkout-1'),
];
const appMatchers = [
  m('alertname', 'KubePodCrashLooping'),
  m('cluster', 'prod-1'),
  m('namespace', 'shop'),
  m('app', 'checkout'),
];

const presets = (p: Partial<PresetsResponse> = {}): PresetsResponse => ({
  source: 'am-prod-1',
  presets: [
    { kind: 'alert', matchers: alertMatchers },
    { kind: 'app', matchers: appMatchers },
  ],
  default_duration: '1h',
  max_duration: '168h',
  ...p,
});

const preview = (p: Partial<PreviewResponse> = {}): PreviewResponse => ({
  matched: 1,
  unanswered_peers: 0,
  alerts: [{ alertname: 'KubePodCrashLooping', pod: 'checkout-1' }],
  confirm_reasons: [],
  ...p,
});

const existing: Silence = {
  source: 'am-prod-1',
  id: '0b9f4c1e-6a7d-4f3b-9c2e-1d5a8e7f6b40',
  matchers: appMatchers,
  starts_at: '2026-12-18T14:00:00Z',
  ends_at: '2026-12-18T16:00:00Z',
  created_by: 'alice',
  comment: 'deploy of checkout',
  state: 'active',
};

async function tick(ms: number) {
  await act(() => vi.advanceTimersByTimeAsync(ms));
}

type Answer = (body: unknown) => Response | Promise<Response>;

let sent: { preview: unknown[]; create: unknown[] };

// mount renders dialog in a session.
async function mount(dialog: ReactNode) {
  render(
    <MemoryRouter>
      <SessionProvider>
        <SessionGate>{dialog}</SessionGate>
      </SessionProvider>
    </MemoryRouter>,
  );
  await tick(0);
}

// show opens the dialog for alert 7 of am-prod-1, or for the silences extend,
// which have no presets to ask for. Every create answers with the next of
// creates, the last one again and again.
async function show(
  opts: {
    presets?: PresetsResponse;
    preview?: Answer;
    creates?: Answer[];
    extend?: [Silence, ...Silence[]];
    preset?: 'alert' | 'app' | 'deployment' | 'node';
  } = {},
) {
  sent = { preview: [], create: [] };
  const creates = opts.creates ?? [() => json(201, { id: 'new' })];
  fetchStub({
    ...signedIn,
    ...(!opts.extend && { 'GET /api/v1/alerts/7/silence': () => json(200, opts.presets ?? presets()) }),
    'POST /api/v1/silences/preview': async (req) => {
      const body: unknown = await req.json();
      sent.preview.push(body);
      return (opts.preview ?? (() => json(200, preview())))(body);
    },
    'POST /api/v1/silences': async (req) => {
      const body: unknown = await req.json();
      sent.create.push(body);
      return (creates[Math.min(sent.create.length, creates.length) - 1] as Answer)(body);
    },
  });
  const onClose = vi.fn();
  const onDone = vi.fn();
  const of = opts.extend
    ? { extend: opts.extend }
    : { alert: makeAlert({ id: 7, source: 'am-prod-1' }), preset: opts.preset };
  await mount(<SilenceDialog {...of} onClose={onClose} onDone={onDone} />);
  return { onClose, onDone };
}

const submit = () => screen.getByRole('button', { name: /^(Create silence|Extend)$/ }) as HTMLButtonElement;

const comment = (text: string) =>
  fireEvent.change(screen.getByLabelText('Comment (required)'), { target: { value: text } });

// why is the text the disabled create or update button points to, null when
// it points to nothing.
const why = () => {
  const id = submit().getAttribute('aria-describedby');
  return id ? (document.getElementById(id)?.textContent ?? '') : null;
};

beforeEach(async () => {
  await initI18n('en');
  vi.useFakeTimers({
    now: new Date('2026-12-18T15:00:00Z'),
    toFake: ['setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'Date'],
  });
});

test('SilenceDialog loads the presets and previews the first one', async () => {
  await show();
  expect((screen.getByRole('radio', { name: 'only this alert' }) as HTMLInputElement).checked).toBe(true);
  expect(screen.queryByRole('radio', { name: 'this alert on the node' })).toBe(null);
  expect(sent.preview).toEqual([{ source: 'am-prod-1', matchers: alertMatchers }]);
  expect(screen.getByText('Matches 1 active alert')).toBeTruthy();
  expect(screen.getByText('alertname=KubePodCrashLooping, pod=checkout-1')).toBeTruthy();
  expect(screen.queryByText('The silence mutes more than this alert')).toBe(null);

  // Another preset is previewed 400 ms after the change.
  fireEvent.click(screen.getByRole('radio', { name: 'this alert for the app' }));
  await tick(399);
  expect(sent.preview).toHaveLength(1);
  await tick(1);
  expect(sent.preview).toEqual([
    { source: 'am-prod-1', matchers: alertMatchers },
    { source: 'am-prod-1', matchers: appMatchers },
  ]);
});

test('SilenceDialog opens the preset asked for', async () => {
  await show({ preset: 'app' });
  expect((screen.getByRole('radio', { name: 'this alert for the app' }) as HTMLInputElement).checked).toBe(true);
  expect(sent.preview).toEqual([{ source: 'am-prod-1', matchers: appMatchers }]);
});

test('SilenceDialog says why it cannot create the silence yet', async () => {
  await show();
  const field = screen.getByLabelText('Comment (required)') as HTMLTextAreaElement;
  expect(field.placeholder).toBe('why silence, a ticket link');
  expect(submit().disabled).toBe(true);
  expect(why()).toBe('A comment is required');

  comment('   ');
  expect(why()).toBe('A comment is required');
  comment('deploy of checkout');
  expect(submit().disabled).toBe(false);
  expect(why()).toBe(null);
  expect(screen.queryByText('A comment is required')).toBe(null);
});

test('SilenceDialog says when the presets did not load and loads them again', async () => {
  let fail = true;
  fetchStub({
    ...signedIn,
    'GET /api/v1/alerts/7/silence': () => (fail ? json(500, { error: 'internal error' }) : json(200, presets())),
    'POST /api/v1/silences/preview': () => json(200, preview()),
  });
  await mount(<SilenceDialog alert={makeAlert({ id: 7, source: 'am-prod-1' })} onClose={vi.fn()} />);
  expect(screen.getByRole('alert').textContent).toBe('Could not load the data.');
  expect(why()).toBe('Could not load the data.');

  fail = false;
  fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await tick(0);
  expect(why()).toBe('A comment is required');
  expect(screen.queryByRole('alert')).toBe(null);
});

test('SilenceDialog says to pick an option before the comment', async () => {
  await show({ preset: 'node' });
  expect(why()).toBe('Pick an option');
  comment('deploy of checkout');
  expect(why()).toBe('Pick an option');
});

test('SilenceDialog says to set the end time', async () => {
  await show();
  comment('deploy of checkout');
  fireEvent.change(screen.getByLabelText('Duration'), { target: { value: 'until' } });
  fireEvent.change(screen.getByLabelText('Until'), { target: { value: '' } });
  expect(why()).toBe('Set the end time');
});

test('SilenceDialog picks nothing when the preset asked for is missing', async () => {
  await show({ preset: 'node' });
  expect(screen.getByText('This alert has no preset "this alert on the node": pick one or edit the matchers.')).toBeTruthy();
  expect(screen.getAllByRole('radio').some((r) => (r as HTMLInputElement).checked)).toBe(false);
  comment('deploy of checkout');
  await tick(1000);
  expect(sent.preview).toEqual([]);
  expect(submit().disabled).toBe(true);

  fireEvent.click(screen.getByRole('radio', { name: 'only this alert' }));
  await tick(400);
  expect(sent.preview).toEqual([{ source: 'am-prod-1', matchers: alertMatchers }]);
  expect(submit().disabled).toBe(false);
});

test('SilenceDialog warns when the silence mutes more than this alert', async () => {
  await show({ preview: () => json(200, preview({ matched: 3, unanswered_peers: 2 })) });
  expect(screen.getByText('Matches 3 active alerts')).toBeTruthy();
  expect(screen.getByText('The silence mutes more than this alert')).toBeTruthy();
  expect(screen.getByText('not answered: 2 peers, the count may be low')).toBeTruthy();
});

test('SilenceDialog asks to confirm a broad silence', async () => {
  await show({ preview: () => json(200, preview({ confirm_reasons: ['no_cluster'] })) });
  comment('deploy of checkout');
  expect(screen.getByText('no cluster matcher on an Alertmanager of several clusters')).toBeTruthy();
  expect(submit().disabled).toBe(true);
  expect(why()).toBe('Check "I understand"');
  fireEvent.click(screen.getByRole('checkbox', { name: 'I understand' }));
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual([
    {
      source: 'am-prod-1',
      matchers: alertMatchers,
      duration: '1h',
      comment: 'deploy of checkout',
      confirmed: ['no_cluster'],
    },
  ]);
});

test('Silence may_exist is not retried', async () => {
  const { onClose, onDone } = await show({
    creates: [() => json(503, { error: 'alertmanager_unavailable', may_exist: true })],
  });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  expect(
    screen.getByText(
      'Alertmanager did not confirm. The silence may have been created: check the Silences page before trying again.',
    ),
  ).toBeTruthy();
  expect(screen.getByRole('link', { name: 'Silences' }).getAttribute('href')).toBe('/silences');
  expect(submit().disabled).toBe(true);
  // The alert says why, once: the button points at it.
  expect(why()).toBe(screen.getByRole('alert').textContent);
  expect(screen.queryByText('The silence may exist')).toBe(null);
  fireEvent.click(submit());
  await tick(30_000);
  expect(sent.create).toHaveLength(1);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([0, 0]);
});

// No answer, or one that cannot tell, may have stored the silence too.
test.each([
  ['no answer', () => Promise.reject(new TypeError('Failed to fetch'))],
  ['500', () => json(500, { error: 'internal' })],
  // A proxy in front of alertdesk may have passed the request on.
  ['the 502 page of a proxy', () => new Response('<h1>nginx</h1>', { status: 502 })],
  ['the 503 page of a proxy', () => new Response('<h1>nginx</h1>', { status: 503 })],
])('Silence after %s is not retried', async (_, answer: Answer) => {
  const { onClose, onDone } = await show({ creates: [answer] });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('Alertmanager did not confirm.', { exact: false })).toBeTruthy();
  expect(submit().disabled).toBe(true);
  fireEvent.click(submit());
  await tick(30_000);
  expect(sent.create).toHaveLength(1);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([0, 0]);
});

test('SilenceDialog sends one request for a click storm', async () => {
  let answer: (r: Response) => void = () => undefined;
  await show({ creates: [() => new Promise<Response>((resolve) => (answer = resolve))] });
  comment('deploy of checkout');
  fireEvent.click(submit());
  fireEvent.click(submit());
  await tick(0);
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toHaveLength(1);
  answer(json(201, { id: 'new' }));
  await tick(0);
});

// esc does what a browser does on Esc: a cancel event, then, unless it was
// prevented, the dialog closes.
function esc(d: HTMLDialogElement) {
  if (fireEvent(d, new Event('cancel', { cancelable: true }))) {
    d.open = false;
    fireEvent(d, new Event('close'));
  }
}

test('SilenceDialog stays open while a create is in flight', async () => {
  let answer: (r: Response) => void = () => undefined;
  const { onClose } = await show({ creates: [() => new Promise<Response>((resolve) => (answer = resolve))] });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  const cancel = screen.getByRole('button', { name: 'Cancel' }) as HTMLButtonElement;
  expect(cancel.disabled).toBe(true);
  expect(why()).toBe('Sending to Alertmanager');
  expect(cancel.getAttribute('aria-describedby')).toBe(submit().getAttribute('aria-describedby'));
  fireEvent.click(cancel);
  const dialog = screen.getByRole('dialog') as HTMLDialogElement;
  esc(dialog);
  // A browser may close it without a cancel it lets the page prevent.
  dialog.open = false;
  fireEvent(dialog, new Event('close'));
  expect(dialog.open).toBe(true);
  expect(onClose.mock.calls.length).toBe(0);

  answer(json(503, { error: 'alertmanager_unavailable', may_exist: true }));
  await tick(0);
  expect(dialog.open).toBe(true);
  expect(screen.getByText('Alertmanager did not confirm.', { exact: false })).toBeTruthy();
  expect(sent.create).toHaveLength(1);
  // Settled: Esc closes it again.
  esc(dialog);
  expect(onClose.mock.calls.length).toBe(1);
});

const leftOut = presets({
  presets: [
    { kind: 'alert', matchers: alertMatchers, left_out: ['alertdesk_labels_trimmed', 'k8s.pod.name'] },
    { kind: 'app', matchers: appMatchers },
  ],
});
const leftOutText = 'without the labels k8s.pod.name and those dropped on intake: other alerts of this rule are muted too';

test('SilenceDialog does not call a preset without some labels only this alert, and asks to confirm it', async () => {
  await show({ presets: leftOut });
  expect(screen.queryByRole('radio', { name: 'only this alert' })).toBe(null);
  expect(screen.getByRole<HTMLInputElement>('radio', { name: 'this alert and similar ones' }).checked).toBe(true);
  expect(screen.getByText(leftOutText)).toBeTruthy();
  comment('known');
  expect(why()).toBe('Check "I understand"');
  agree();
  fireEvent.click(submit());
  await tick(0);
  // The server asked for nothing: what it may find now is still to be confirmed.
  expect((sent.create[0] as { confirmed: string[] }).confirmed).toEqual([]);
});

test.each([
  [['a', 'k8s.pod.name'], 'without the labels a, k8s.pod.name: other alerts of this rule are muted too'],
  [['alertdesk_labels_trimmed'], 'without the labels dropped on intake: other alerts of this rule are muted too'],
])('SilenceDialog names the left out labels %j', async (left_out, want) => {
  await show({ presets: presets({ presets: [{ kind: 'alert', matchers: alertMatchers, left_out }] }) });
  expect(screen.getByText(want)).toBeTruthy();
});

test('SilenceDialog asks about left out labels only for the preset that lacks them', async () => {
  await show({ presets: leftOut });
  agree();
  fireEvent.click(screen.getByRole('radio', { name: 'this alert for the app' }));
  await tick(400);
  expect(screen.queryByText(leftOutText)).toBe(null);
  expect(screen.queryByRole('checkbox', { name: 'I understand' })).toBe(null);
  fireEvent.click(screen.getByRole('radio', { name: 'this alert and similar ones' }));
  await tick(400);
  expect(screen.getByRole<HTMLInputElement>('checkbox', { name: 'I understand' }).checked).toBe(false);
});

test('SilenceDialog asks again when the server has a reason that was not shown', async () => {
  await show({
    presets: leftOut,
    creates: [
      () => json(409, { error: 'confirm_required', confirm_reasons: ['matches_many'], unanswered_peers: 0 }),
      () => json(201, { id: 'new' }),
    ],
  });
  comment('known');
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('matches more than 10 alerts')).toBeTruthy();
  expect(submit().disabled).toBe(true);
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect((sent.create[1] as { confirmed: string[] }).confirmed).toEqual(['matches_many']);
});

test('SilenceDialog does not blame the matchers for a preview that a proxy refused', async () => {
  await show({ preview: () => new Response('<h1>nginx</h1>', { status: 400 }) });
  comment('deploy of checkout');
  expect(submit().disabled).toBe(false);
  expect(document.body.textContent).not.toContain('check the matchers');
});

// The preview failed, so the first the user hears of a reason is the 409 of one
// of the two silences: it confirms nothing about the other.
test('Silence of a deployment asks about a reason that only its pods have', async () => {
  await show({
    ...ofDeployment,
    preview: () => json(503, { error: 'alertmanager_unavailable' }),
    creates: [
      () => json(409, { error: 'confirm_required', confirm_reasons: ['no_alertname'], unanswered_peers: 0 }),
      () => json(201, { id: 'a' }),
      () => json(409, { error: 'confirm_required', confirm_reasons: ['matches_many', 'no_alertname'], unanswered_peers: 0 }),
      () => json(201, { id: 'b' }),
    ],
  });
  comment('known');
  fireEvent.click(submit());
  await tick(0);
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('matches more than 10 alerts')).toBeTruthy();
  expect(submit().disabled).toBe(true);
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create.map((b) => (b as { confirmed: string[] }).confirmed)).toEqual([
    [],
    ['no_alertname'],
    ['no_alertname'],
    ['matches_many', 'no_alertname'],
  ]);
});

test('SilenceDialog resends with confirmed only on a click', async () => {
  const { onClose, onDone } = await show({
    creates: [
      () => json(409, { error: 'confirm_required', confirm_reasons: ['matches_many'], unanswered_peers: 1 }),
      () => json(201, { id: 'new' }),
    ],
  });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('matches more than 10 alerts')).toBeTruthy();
  expect(screen.getByText('not answered: 1 peer, the count may be low')).toBeTruthy();
  await tick(30_000);
  expect(sent.create).toHaveLength(1);
  expect(submit().disabled).toBe(true);

  fireEvent.click(screen.getByRole('checkbox', { name: 'I understand' }));
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toHaveLength(2);
  expect((sent.create[1] as { confirmed: string[] }).confirmed).toEqual(['matches_many']);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('SilenceDialog offers no duration above the maximum', async () => {
  await show({ presets: presets({ max_duration: '24h' }) });
  const options = within(screen.getByLabelText('Duration')).getAllByRole('option');
  expect(options.map((o) => o.textContent)).toEqual(['1h', '4h', '1d', 'until a time']);
  expect(screen.getByText('ends 16:00')).toBeTruthy();
});

// The server's own words stay out of the text, in the title only.
test('SilenceDialog blocks Submit on a preview validation error', async () => {
  await show({ preview: () => json(400, { error: 'invalid regex in matcher "x"' }) });
  comment('deploy of checkout');
  const refused = screen.getByText('Refused: check the matchers, the time and the comment');
  expect(refused.title).toBe('invalid regex in matcher "x"');
  expect(document.body.textContent).not.toContain('invalid regex');
  expect(submit().disabled).toBe(true);
  expect(why()).toBe('Fix the matchers');
});

test('SilenceDialog tells why Alertmanager refused', async () => {
  await show({
    creates: [
      () => json(502, { error: 'alertmanager', detail: 'silence invalid: <b>bad</b> matcher' }),
      () => json(503, { error: 'alertmanager_unavailable' }),
    ],
  });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('Alertmanager refused the request').title).toBe('silence invalid: <b>bad</b> matcher');
  expect(document.body.textContent).not.toContain('silence invalid');
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('Alertmanager is unavailable')).toBeTruthy();
  expect(submit().disabled).toBe(false);
});

// The SPA offers no silence to a user without the right; a session older
// than the change of the right still may.
test('SilenceDialog says the user may not silence when the server forbids it', async () => {
  await show({ creates: [() => json(403, { error: 'silence_forbidden' })] });
  comment('deploy of checkout');
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('You may not silence alerts. The groups in auth.ldap.silence_groups grant it.')).toBeTruthy();
  expect(screen.queryByText('Alertmanager did not confirm.', { exact: false })).toBe(null);
});

test('SilenceDialog says when the silence to extend is gone', async () => {
  const { onClose } = await show({ extend: [existing], creates: [() => json(404, { error: 'not found' })] });
  const update = screen.getByRole('button', { name: 'Extend' }) as HTMLButtonElement;
  fireEvent.click(update);
  await tick(0);
  expect(screen.getByText('This silence no longer exists: reload the page.')).toBeTruthy();
  expect(screen.queryByText('Alertmanager did not confirm.', { exact: false })).toBe(null);
  expect(onClose.mock.calls.length).toBe(0);
});

test('SilenceDialog shows each matcher as its name, operator and value apart', async () => {
  const regex = { ...m('pod', 'a-.*'), is_regex: true, is_equal: false };
  await show({ presets: presets({ presets: [{ kind: 'alert', matchers: [m('namespace', 'shop'), regex] }] }) });
  const chips = [...document.querySelectorAll('dialog .chip')];
  expect(chips.map((c) => [...c.children].map((e) => `${e.className}:${e.textContent}`))).toEqual([
    ['label-name:namespace', 'label-op:=', 'label-value:shop'],
    ['label-name:pod', 'label-op:!~', 'label-value:a-.*'],
  ]);
});

test('SilenceDialog words an error it has no text for', async () => {
  await show({ preview: () => json(500, { error: 'internal error' }) });
  expect(screen.getByText('The request failed.')).toBeTruthy();
});

test('SilenceDialog edits the matchers', async () => {
  await show();
  fireEvent.click(screen.getByText('Edit matchers'));
  const values = screen.getAllByRole('textbox', { name: 'Value' });
  fireEvent.change(values[3] as HTMLElement, { target: { value: 'checkout-.*' } });
  fireEvent.click(screen.getAllByRole('checkbox', { name: 'regex' })[3] as HTMLElement);
  fireEvent.click(screen.getAllByRole('button', { name: 'Remove matcher' })[2] as HTMLElement);
  await tick(400);
  expect(sent.preview.at(-1)).toEqual({
    source: 'am-prod-1',
    matchers: [
      m('alertname', 'KubePodCrashLooping'),
      m('cluster', 'prod-1'),
      { ...m('pod', 'checkout-.*'), is_regex: true },
    ],
  });
  // No preset says this any more.
  expect(screen.getAllByRole('radio').some((r) => (r as HTMLInputElement).checked)).toBe(false);
  fireEvent.click(screen.getByRole('button', { name: 'Add matcher' }));
  expect(screen.getAllByRole('textbox', { name: 'Name' })).toHaveLength(4);
});

test('SilenceDialog extends a silence until a given time', async () => {
  const { onClose, onDone } = await show({ extend: [existing] });
  expect(screen.getByText('Source: am-prod-1')).toBeTruthy();
  expect(screen.queryAllByRole('radio')).toEqual([]);
  expect(screen.getByRole('dialog', { name: 'Extend the silence' })).toBeTruthy();
  expect(screen.getByText('checkout', { selector: '.label-value' })).toBeTruthy();
  expect(sent.preview).toEqual([{ source: 'am-prod-1', matchers: appMatchers }]);
  expect((screen.getByLabelText('Comment (required)') as HTMLTextAreaElement).value).toBe('deploy of checkout');

  fireEvent.change(screen.getByLabelText('Extend'), { target: { value: 'until' } });
  fireEvent.change(screen.getByLabelText('Until'), { target: { value: '2026-12-18T18:30' } });
  fireEvent.click(screen.getByRole('button', { name: 'Extend' }));
  await tick(0);
  expect(sent.create).toEqual([
    {
      source: 'am-prod-1',
      id: existing.id,
      matchers: appMatchers,
      ends_at: '2026-12-18T18:30:00.000Z',
      comment: 'deploy of checkout',
      confirmed: [],
    },
  ]);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

// The action the dialog is for stands out like the other primary buttons;
// Cancel stays plain.
test('SilenceDialog marks its action as the primary button', async () => {
  await show();
  expect(submit().classList.contains('primary')).toBe(true);
  expect(screen.getByRole('button', { name: 'Cancel' }).classList.contains('primary')).toBe(false);
});

test('SilenceDialog extends from the current end', async () => {
  await show({ extend: [existing] });
  expect((screen.getByLabelText('Extend') as HTMLSelectElement).selectedOptions[0]?.textContent).toBe('by 1h');
  expect(screen.getByText('ends 17:00')).toBeTruthy();
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual([
    {
      source: 'am-prod-1',
      id: existing.id,
      matchers: appMatchers,
      ends_at: '2026-12-18T17:00:00.000Z',
      comment: 'deploy of checkout',
      confirmed: [],
    },
  ]);
});

test('SilenceDialog takes no end before the current one of the silence it extends', async () => {
  await show({ extend: [existing] });
  fireEvent.change(screen.getByLabelText('Extend'), { target: { value: 'until' } });
  const until = screen.getByLabelText('Until') as HTMLInputElement;
  expect([until.value, until.min, until.max]).toEqual(['2026-12-18T17:00', '2026-12-18T16:00', '2026-12-25T15:00']);
  fireEvent.change(until, { target: { value: '2026-12-18T15:30' } });
  expect(why()).toBe('The end is no earlier than 16:00');
  expect(submit().disabled).toBe(true);
});

// The field takes whole minutes: the earliest end it offers is the next one.
test('SilenceDialog asks for the minute after an end within a minute', async () => {
  await show({ extend: [{ ...existing, ends_at: '2026-12-18T16:00:30Z' }] });
  fireEvent.change(screen.getByLabelText('Extend'), { target: { value: 'until' } });
  const until = screen.getByLabelText('Until') as HTMLInputElement;
  expect(until.min).toBe('2026-12-18T16:01');
  fireEvent.change(until, { target: { value: '2026-12-18T16:00' } });
  expect(why()).toBe('The end is no earlier than 16:01');
  fireEvent.change(until, { target: { value: '2026-12-18T16:01' } });
  expect(why()).toBe(null);
});

test('SilenceDialog says a silence longer than the longest one cannot be extended', async () => {
  await show({ extend: [{ ...existing, ends_at: '2027-02-16T14:00:00Z' }] });
  const options = within(screen.getByLabelText('Extend')).getAllByRole('option');
  expect(options.map((o) => o.textContent)).toEqual(['until a time']);
  expect(why()).toBe('The silence is already longer than 7d: it cannot be extended');
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual([]);
});

// Under an hour left below the longest silence: no duration fits, and the
// end field opens at the longest end rather than empty.
test('SilenceDialog extends a silence near the longest one up to the longest end', async () => {
  await show({ extend: [{ ...existing, ends_at: '2026-12-25T14:30:00Z' }] });
  const options = within(screen.getByLabelText('Extend')).getAllByRole('option');
  expect(options.map((o) => o.textContent)).toEqual(['until a time']);
  expect((screen.getByLabelText('Until') as HTMLInputElement).value).toBe('2026-12-25T15:00');
  expect(why()).toBe(null);
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual([
    {
      source: 'am-prod-1',
      id: existing.id,
      matchers: appMatchers,
      ends_at: '2026-12-25T15:00:00.000Z',
      comment: 'deploy of checkout',
      confirmed: [],
    },
  ]);
});

// The dialog stayed open past the end: there is nothing left to keep.
test('SilenceDialog extends a silence that has ended from now', async () => {
  await show({ extend: [{ ...existing, ends_at: '2026-12-18T14:30:00Z' }] });
  expect(screen.getByText('ends 16:00')).toBeTruthy();
});

test('SilenceDialog previews no empty matcher and says to fix it', async () => {
  await show();
  fireEvent.click(screen.getByText('Edit matchers'));
  fireEvent.click(screen.getByRole('button', { name: 'Add matcher' }));
  await tick(1000);
  const bodies = sent.preview as { matchers: Matcher[] }[];
  expect(bodies.filter((b) => b.matchers.some((x) => x.name === ''))).toEqual([]);
  expect(why()).toBe('Fix the matchers');
  expect([...document.querySelectorAll('dialog .chip')].map((c) => c.textContent)).not.toContain('=');
  expect(document.querySelector('dialog .preview')).toBe(null);
});

test('SilenceDialog refuses an end past the longest silence before sending', async () => {
  await show();
  comment('deploy of checkout');
  fireEvent.change(screen.getByLabelText('Duration'), { target: { value: 'until' } });
  fireEvent.change(screen.getByLabelText('Until'), { target: { value: '2027-01-27T15:00' } });
  expect(why()).toBe('At most 7d');
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual([]);
});

// Alertmanager takes silences that alertdesk does not, and nothing in the
// dialog mends their matchers.
test.each<[string, Partial<Silence>, string | null]>([
  [
    'without an exact condition',
    { matchers: [{ ...m('pod', 'checkout-.*'), is_regex: true }] },
    'The silence has no exact condition (name=value), so alertdesk cannot extend it. Extend it in Alertmanager.',
  ],
  [
    'with a name alertdesk does not take',
    { matchers: [m('app-name', 'checkout')] },
    'alertdesk does not take the conditions of this silence and cannot extend it. Extend it in Alertmanager.',
  ],
  ['with a long comment', { comment: 'é'.repeat(501) }, 'The comment is too long: 1002 of 1000 bytes'],
  // Alertmanager compiled it, in Go.
  ['with a regex JS cannot read', { matchers: [m('app', 'shop'), { ...m('pod', '\\Qa(b\\E'), is_regex: true }] }, null],
])('SilenceDialog says whether it can extend a silence %s', async (_, p, want) => {
  await show({ extend: [{ ...existing, ...p }] });
  expect(why()).toBe(want);
});

// The rules of internal/silence/rules.go Validate.
test.each<[string, Matcher[], boolean]>([
  ['one equality', [m('alertname', 'X')], true],
  ['none', [], false],
  ['31', Array.from({ length: 31 }, (_, i) => m(`l${i}`, 'x')), false],
  ['30', Array.from({ length: 30 }, (_, i) => m(`l${i}`, 'x')), true],
  ['an empty name', [m('alertname', 'X'), m('', '')], false],
  ['a name with a dash', [m('alertname', 'X'), m('app-name', 'x')], false],
  ['1024 bytes', [m('alertname', 'X'), m('pod', 'é'.repeat(512))], true],
  ['1025 bytes', [m('alertname', 'X'), m('pod', 'é'.repeat(512) + 'x')], false],
  ['a bad regex', [m('alertname', 'X'), { ...m('pod', 'a(b'), is_regex: true }], false],
  ['a regex of Go flags', [m('alertname', 'X'), { ...m('pod', '(?i)Checkout-.*'), is_regex: true }], true],
  ['a named group of Go', [m('alertname', 'X'), { ...m('pod', '(?P<app>[a-z]+)-1'), is_regex: true }], true],
  ['only a regex', [{ ...m('pod', 'a.*'), is_regex: true }], false],
  ['only a negation', [{ ...m('pod', 'a'), is_equal: false }], false],
  ['only an empty value', [m('pod', '')], false],
])('validMatchers: %s', (_, ms, want) => {
  expect(validMatchers(ms)).toBe(want);
});

const deployMatchers = [m('cluster', 'prod-1'), m('namespace', 'shop'), m('deployment', 'checkout')];
const podMatchers = [
  m('cluster', 'prod-1'),
  m('namespace', 'shop'),
  { ...m('pod', 'checkout-[a-z0-9]+'), is_regex: true },
];
const ofDeployment = {
  preset: 'deployment' as const,
  presets: presets({
    presets: [
      { kind: 'alert', matchers: alertMatchers },
      { kind: 'deployment', matchers: deployMatchers, pod_matchers: podMatchers },
    ],
  }),
  // One alert of the deployment, two of its pods, one that names both.
  preview: (body: unknown) => {
    const pods = (body as { matchers: Matcher[] }).matchers[2]?.name === 'pod';
    const both = { alertname: 'HighMemory', deployment: 'checkout', pod: 'checkout-1' };
    const alerts = pods
      ? [both, { alertname: 'KubePodCrashLooping', pod: 'checkout-1' }, { alertname: 'KubePodCrashLooping', pod: 'checkout-2' }]
      : [{ alertname: 'KubeDeploymentRolloutStuck', deployment: 'checkout' }, both];
    return json(200, preview({ matched: alerts.length, alerts, confirm_reasons: ['no_alertname'] }));
  },
};
const matchersOf = (bodies: unknown[]) => bodies.map((b) => (b as { matchers: Matcher[] }).matchers);
const agree = () => fireEvent.click(screen.getByRole('checkbox', { name: /^I understand/ }));

test('Silence of a deployment creates one for it and one for its pods, previewed together', async () => {
  const { onClose, onDone } = await show(ofDeployment);
  expect(screen.getByRole<HTMLInputElement>('radio', { name: 'the whole deployment checkout with its pods' }).checked).toBe(
    true,
  );
  expect(matchersOf(sent.preview)).toEqual([deployMatchers, podMatchers]);
  // The alert both silences match counts once.
  expect(screen.getByText('Matches 4 active alerts')).toBeTruthy();
  expect(document.querySelectorAll('dialog .matched li')).toHaveLength(4);
  expect(screen.queryByText('Edit matchers')).toBe(null);
  comment('known');
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(matchersOf(sent.create)).toEqual([deployMatchers, podMatchers]);
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(onDone).toHaveBeenCalledTimes(1);
});

test('Silence of a deployment whose pods fail says so and sends only the rest again', async () => {
  const { onClose, onDone } = await show({
    ...ofDeployment,
    creates: [
      () => json(201, { id: 'a' }),
      () => json(502, { error: 'alertmanager', detail: 'x' }),
      () => json(201, { id: 'b' }),
    ],
  });
  comment('known');
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(onClose).not.toHaveBeenCalled();
  expect(screen.getByText('The deployment is silenced, its pods are not yet.')).toBeTruthy();
  expect(screen.queryAllByRole('radio')).toEqual([]);
  fireEvent.click(submit());
  await tick(0);
  expect(matchersOf(sent.create)).toEqual([deployMatchers, podMatchers, podMatchers]);
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(onDone).toHaveBeenCalledTimes(1);
});

test('Silence of a deployment left half done still tells the caller', async () => {
  const { onClose, onDone } = await show({
    ...ofDeployment,
    creates: [() => json(201, { id: 'a' }), () => json(502, { error: 'alertmanager' })],
  });
  comment('known');
  agree();
  fireEvent.click(submit());
  await tick(0);
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(onClose).toHaveBeenCalledTimes(1);
  expect(onDone).toHaveBeenCalledTimes(1);
});

// The Silences page shows one of the two: that is not the whole deployment.
test.each<[string, Answer[]]>([
  ['the deployment', [() => json(503, { error: 'alertmanager_unavailable', may_exist: true })]],
  ['its pods', [() => json(201, { id: 'a' }), () => json(503, { error: 'alertmanager_unavailable', may_exist: true })]],
])('Silence of a deployment not confirmed for %s says that it takes two', async (_, creates) => {
  await show({ ...ofDeployment, creates });
  comment('known');
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toHaveLength(creates.length);
  expect(screen.getByRole('alert').textContent).toContain(
    'check the Silences page before trying again. A deployment takes two silences: one for itself and one for its pods.',
  );
  // Whether the pods are silenced is not known.
  expect(screen.queryByText('The deployment is silenced, its pods are not yet.')).toBe(null);
});

// The snapshot changed since the list was read, and with it the deployment.
test('SilenceDialog leaves no placeholder in the name of a missing deployment preset', async () => {
  await show({ preset: 'deployment' });
  expect(
    screen.getByText('This alert has no preset "the whole deployment with its pods": pick one or edit the matchers.'),
  ).toBeTruthy();
});

// The two silences that ofDeployment makes, that of the pods ending an hour
// later.
const ownSilence: Silence = { ...existing, cluster: 'prod-1', id: 'a', matchers: deployMatchers, pair_id: 'b' };
const podsSilence: Silence = {
  ...existing,
  id: 'b',
  matchers: podMatchers,
  ends_at: '2026-12-18T17:00:00Z',
  pair_id: 'a',
};
const extendBoth = {
  extend: [ownSilence, podsSilence] satisfies [Silence, Silence],
  preview: ofDeployment.preview,
};
const idsOf = (bodies: unknown[]) => bodies.map((b) => (b as { id: string }).id);
const endsOf = (bodies: unknown[]) => bodies.map((b) => (b as { ends_at: string }).ends_at);
const bothText =
  'This extends both silences of the deployment checkout, the one for itself and the one for its pods, to the same end.';

test('SilenceDialog extends both silences of a deployment to one end, previewed together', async () => {
  const { onClose, onDone } = await show(extendBoth);
  expect(screen.getByText(bothText)).toBeTruthy();
  expect(screen.getByText('Cluster: prod-1')).toBeTruthy();
  expect([...document.querySelectorAll('dialog .labels')].map((l) => l.textContent)).toEqual([
    'cluster=prod-1namespace=shopdeployment=checkout',
    'cluster=prod-1namespace=shoppod=~checkout-[a-z0-9]+',
  ]);
  expect(matchersOf(sent.preview)).toEqual([deployMatchers, podMatchers]);
  // The alert both silences match counts once.
  expect(screen.getByText('Matches 4 active alerts')).toBeTruthy();
  expect(screen.queryByText('The silence mutes more than this alert')).toBe(null);
  // An hour past the later of the two ends: neither gets shorter.
  expect(screen.getByText('ends 18:00')).toBeTruthy();
  expect(why()).toBe('Check "I understand"');
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toEqual(
    [ownSilence, podsSilence].map(({ id, matchers }) => ({
      source: 'am-prod-1',
      id,
      matchers,
      ends_at: '2026-12-18T18:00:00.000Z',
      comment: 'deploy of checkout',
      confirmed: ['no_alertname'],
    })),
  );
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('SilenceDialog takes no end before the later one of the two silences it extends', async () => {
  await show(extendBoth);
  fireEvent.change(screen.getByLabelText('Extend'), { target: { value: 'until' } });
  expect((screen.getByLabelText('Until') as HTMLInputElement).min).toBe('2026-12-18T17:00');
  fireEvent.change(screen.getByLabelText('Until'), { target: { value: '2026-12-18T16:30' } });
  expect(why()).toBe('The end is no earlier than 17:00');
});

// Alertmanager gives an updated silence a new id and makes a second one of an
// update to the old id: what is extended is never sent again.
test('SilenceDialog extends only the pods again when the deployment is extended already', async () => {
  const { onClose, onDone } = await show({
    ...extendBoth,
    creates: [
      () => json(201, { id: 'a2' }),
      () => json(502, { error: 'alertmanager', detail: 'x' }),
      () => json(201, { id: 'b2' }),
    ],
  });
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByText('The silence of the deployment is extended, that of its pods is not yet.')).toBeTruthy();
  expect(screen.getByText('Alertmanager refused the request')).toBeTruthy();
  expect(screen.queryByText(bothText)).toBe(null);
  expect(document.querySelectorAll('dialog .labels')).toHaveLength(1);
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([0, 0]);
  fireEvent.click(submit());
  await tick(0);
  expect(idsOf(sent.create)).toEqual(['a', 'b', 'b']);
  expect(matchersOf(sent.create)).toEqual([deployMatchers, podMatchers, podMatchers]);
  expect(new Set(endsOf(sent.create))).toEqual(new Set(['2026-12-18T18:00:00.000Z']));
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});

test('SilenceDialog extends nothing of a deployment without the right', async () => {
  const { onDone } = await show({ ...extendBoth, creates: [() => json(403, { error: 'silence_forbidden' })] });
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(idsOf(sent.create)).toEqual(['a']);
  expect(screen.getByText('You may not silence alerts. The groups in auth.ldap.silence_groups grant it.')).toBeTruthy();
  expect(screen.getByText(bothText)).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(onDone).not.toHaveBeenCalled();
});

// The ids the caller holds may be of silences that are replaced by now: it
// reads them anew before anybody can extend them again.
test.each<[string, Answer[], string]>([
  [
    'the deployment',
    [() => json(503, { error: 'alertmanager_unavailable', may_exist: true })],
    'It is not known whether the silence of the deployment is extended. That of its pods is not.',
  ],
  [
    'its pods',
    [() => json(201, { id: 'a2' }), () => Promise.reject(new TypeError('Failed to fetch'))],
    'The silence of the deployment is extended. It is not known whether that of its pods is.',
  ],
])('SilenceDialog does not retry an extension not confirmed for %s', async (_, creates, known) => {
  const { onClose, onDone } = await show({ ...extendBoth, creates });
  agree();
  fireEvent.click(submit());
  await tick(0);
  expect(screen.getByRole('alert').textContent).toBe(
    `Alertmanager did not confirm the extension. Check when the silence ends before trying again. ${known} Silences`,
  );
  expect(screen.queryByText('The silence of the deployment is extended, that of its pods is not yet.')).toBe(null);
  expect(submit().disabled).toBe(true);
  fireEvent.click(submit());
  await tick(0);
  expect(sent.create).toHaveLength(creates.length);
  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect([onClose.mock.calls.length, onDone.mock.calls.length]).toEqual([1, 1]);
});
