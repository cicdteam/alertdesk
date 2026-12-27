// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { fireEvent, render, screen, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router';
import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { SessionGate, SessionProvider } from '../session';
import { cannotSilence, fetchStub, signedIn } from '../test/fetchStub';
import { SilenceById } from './SilenceById';

beforeEach(async () => {
  await initI18n('en');
});

// No route answers the alert: asking for it would fail the test.
test('SilenceById tells a user without the right that they may not silence, and loads nothing', async () => {
  fetchStub({ ...signedIn, ...cannotSilence });
  const onClose = vi.fn();
  render(
    <MemoryRouter>
      <SessionProvider>
        <SessionGate>
          <SilenceById id={8} preset="node" onClose={onClose} />
        </SessionGate>
      </SessionProvider>
    </MemoryRouter>,
  );
  const dialog = await screen.findByRole('dialog', { name: 'Silence the alert' });
  expect(within(dialog).getByRole('alert').textContent).toBe(
    'You may not silence alerts. The groups in auth.ldap.silence_groups grant it.',
  );
  expect(within(dialog).getAllByRole('button').map((b) => b.textContent)).toEqual(['Close']);
  fireEvent.click(within(dialog).getByRole('button', { name: 'Close' }));
  expect(onClose).toHaveBeenCalledTimes(1);
});

test('SilenceById offers a retry after a 404 of a proxy', async () => {
  fetchStub({ ...signedIn, 'GET /api/v1/alerts/8': () => new Response('<h1>nginx</h1>', { status: 404 }) });
  render(
    <MemoryRouter>
      <SessionProvider>
        <SessionGate>
          <SilenceById id={8} preset="node" onClose={vi.fn()} />
        </SessionGate>
      </SessionProvider>
    </MemoryRouter>,
  );
  expect(await screen.findByRole('button', { name: 'Try again' })).toBeTruthy();
  expect(screen.getByRole('alert').textContent).not.toBe('This alert is gone.');
});
