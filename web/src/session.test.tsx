// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { Link, MemoryRouter } from 'react-router';
import { expect, test, vi } from 'vitest';
import { SessionProvider, useSessionState } from './session';
import { fetchStub, signedIn } from './test/fetchStub';

const rendered = vi.fn();

function Probe() {
  const { me } = useSessionState();
  rendered();
  return <span>{me?.login}</span>;
}

test('the session context value survives a navigation', async () => {
  fetchStub(signedIn);
  render(
    <MemoryRouter>
      <SessionProvider>
        <Probe />
        <Link to="/alerts">alerts</Link>
      </SessionProvider>
    </MemoryRouter>,
  );
  await screen.findByText('oncall');
  const before = rendered.mock.calls.length;
  // The provider renders again for the new location; its consumers must not.
  await userEvent.click(screen.getByRole('link', { name: 'alerts' }));
  expect(rendered.mock.calls.length).toBe(before);
});
