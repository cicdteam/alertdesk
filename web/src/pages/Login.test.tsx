// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, useLocation, useNavigate } from 'react-router';
import { beforeEach, expect, test } from 'vitest';
import { getJSON } from '../api/client';
import { App } from '../App';
import { initI18n } from '../i18n';
import { fetchStub, json, pending, signedIn } from '../test/fetchStub';

function LocationProbe() {
  const l = useLocation();
  return <output data-testid="location">{l.pathname + l.search}</output>;
}

function renderAt(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <App />
      <LocationProbe />
    </MemoryRouter>,
  );
}

const location = () => screen.getByTestId('location').textContent;
const input = (label: string) => screen.getByLabelText(label) as HTMLInputElement;
const unauthenticated = () => json(401, { error: 'unauthenticated' });

// stubLogin serves me and settings as signed out until login answers OK, and
// returns the last login body. The pages behind the login never answer.
function stubLogin(answer: () => Response): () => unknown {
  let session = false;
  let body: unknown;
  fetchStub({
    'GET /api/v1/auth/me': () => (session ? signedIn['GET /api/v1/auth/me']() : unauthenticated()),
    'GET /api/v1/settings': () => (session ? signedIn['GET /api/v1/settings']() : unauthenticated()),
    'GET /api/v1/dashboard': pending,
    'GET /api/v1/alerts': pending,
    'GET /api/v1/sources': pending,
    'POST /api/v1/auth/login': async (req) => {
      body = await req.json();
      const res = answer();
      session = res.ok;
      return res;
    },
  });
  return () => body;
}

async function signIn() {
  await userEvent.type(await screen.findByLabelText('Login'), 'oncall');
  await userEvent.type(input('Password'), 'secret');
  await userEvent.click(screen.getByRole('button', { name: 'Sign in' }));
}

beforeEach(async () => {
  await initI18n('en');
});

test('Login returns to next', async () => {
  const body = stubLogin(() => json(200, { login: 'oncall', name: 'On Call' }));
  renderAt('/login?next=%2Falerts%3Fcluster%3Dprod-1');
  await signIn();
  await waitFor(() => expect(location()).toBe('/alerts?cluster=prod-1'));
  expect(body()).toEqual({ login: 'oncall', password: 'secret' });
  expect(screen.getByText('On Call')).toBeTruthy();
});

test('Login ignores a next that leaves the site', async () => {
  stubLogin(() => json(200, { login: 'oncall', name: 'On Call' }));
  renderAt('/login?next=%2F%2Fevil.example.com');
  await signIn();
  await waitFor(() => expect(location()).toBe('/'));
});

test('Login keeps the login and clears the password on invalid_credentials', async () => {
  stubLogin(() => json(401, { error: 'invalid_credentials' }));
  renderAt('/login');
  await signIn();
  expect((await screen.findByRole('alert')).textContent).toBe('Wrong login or password');
  expect([input('Login').value, input('Password').value]).toEqual(['oncall', '']);
  expect(location()).toBe('/login');
});

// The user types the password again without reaching for the mouse.
test('Login puts the cursor back in the password after invalid_credentials', async () => {
  stubLogin(() => json(401, { error: 'invalid_credentials' }));
  renderAt('/login');
  await signIn();
  await screen.findByRole('alert');
  expect(document.activeElement).toBe(input('Password'));
});

test('Login says when to try again after too_many_attempts', async () => {
  stubLogin(() => json(429, { error: 'too_many_attempts' }, { 'Retry-After': '300' }));
  renderAt('/login');
  await signIn();
  expect((await screen.findByRole('alert')).textContent).toBe('Too many attempts, try again in 5\u00a0min');
  expect(input('Password').value).toBe('secret');
});

test('Login has a message per error code', async () => {
  for (const [status, code, want] of [
    [403, 'not_in_group', 'You are not in the on-call group'],
    [503, 'ldap_unavailable', 'Directory is unavailable, try later'],
    [500, 'internal error', 'Login failed'],
  ] as const) {
    stubLogin(() => json(status, { error: code }));
    renderAt('/login');
    await signIn();
    expect((await screen.findByRole('alert')).textContent).toBe(want);
    cleanup();
  }
});

test('a signed-out visit goes to login', async () => {
  stubLogin(unauthenticated);
  renderAt('/rules?cluster=prod-1');
  await waitFor(() => expect(location()).toBe('/login?next=%2Frules%3Fcluster%3Dprod-1'));
  await screen.findByLabelText('Login');
});

test('expired session goes to login', async () => {
  fetchStub({ ...signedIn, 'GET /api/v1/dashboard': pending, 'GET /api/v1/alerts': unauthenticated });
  renderAt('/alerts?cluster=prod-1');
  await screen.findByRole('link', { name: 'Dashboard' });
  await act(() => getJSON('/api/v1/alerts').catch(() => undefined));
  expect(location()).toBe('/login?next=%2Falerts%3Fcluster%3Dprod-1');
  await screen.findByLabelText('Login');
});

// Back goes one step back in the history.
function Back() {
  const navigate = useNavigate();
  return (
    <button type="button" onClick={() => void navigate(-1)}>
      back
    </button>
  );
}

test('logout goes to login', async () => {
  let answer: (r: Response) => void = () => undefined;
  let calls = 0;
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': pending,
    'GET /api/v1/alerts': pending,
    'POST /api/v1/auth/logout': () => {
      calls++;
      return new Promise<Response>((resolve) => {
        answer = resolve;
      });
    },
  });
  render(
    <MemoryRouter initialEntries={['/alerts']}>
      <App />
      <LocationProbe />
      <Back />
    </MemoryRouter>,
  );
  const logout = (await screen.findByRole('button', { name: 'Log out' })) as HTMLButtonElement;
  await userEvent.click(logout);
  expect(logout.disabled).toBe(true);
  await userEvent.click(logout);
  expect(calls).toBe(1);

  await act(async () => answer(new Response(null, { status: 204 })));
  await screen.findByLabelText('Login');
  expect(location()).toBe('/login');
  // The session dropped the user: going back asks to sign in again.
  await userEvent.click(screen.getByRole('button', { name: 'back' }));
  await waitFor(() => expect(location()).toBe('/login?next=%2Falerts'));
});

test('with authentication disabled login goes home and the header warns', async () => {
  fetchStub({
    'GET /api/v1/auth/me': () => json(200, { login: 'anonymous', name: '', auth_mode: 'none', can_silence: true }),
    'GET /api/v1/settings': signedIn['GET /api/v1/settings'],
    'GET /api/v1/dashboard': pending,
  });
  renderAt('/login?next=%2Falerts');
  await screen.findByText('authentication disabled');
  expect(location()).toBe('/');
  expect(screen.queryByRole('button', { name: 'Log out' })).toBe(null);
});

test('a failed session load offers a retry', async () => {
  let fail = true;
  fetchStub({
    ...signedIn,
    'GET /api/v1/dashboard': pending,
    'GET /api/v1/auth/me': () => (fail ? json(500, { error: 'internal error' }) : signedIn['GET /api/v1/auth/me']()),
  });
  renderAt('/');
  expect((await screen.findByRole('alert')).textContent).toBe('Could not load alertdesk.');
  fail = false;
  await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
  await screen.findByRole('link', { name: 'Dashboard' });
});

// The login page names the product, says what it is for and links to the
// source code like the header behind it.
test('Login names alertdesk and links to the source code', async () => {
  await initI18n('ru');
  stubLogin(() => json(200, {}));
  renderAt('/login');
  expect(await screen.findByRole('heading', { level: 1, name: 'alertdesk' })).toBeTruthy();
  expect(screen.getByText('Пульт дежурного: что горит, где и почему')).toBeTruthy();
  expect(screen.getByRole('heading', { level: 2, name: 'Вход' })).toBeTruthy();
  const link = screen.getByRole('link', { name: 'Исходный код на GitHub' });
  expect(link.getAttribute('href')).toBe('https://github.com/cicdteam/alertdesk');
});

// Signing in is the one thing the page is for.
test('Login submits with the primary button', async () => {
  stubLogin(() => json(200, {}));
  renderAt('/login');
  expect((await screen.findByRole('button', { name: 'Sign in' })).className).toBe('primary');
});

// A browser that drops the session cookie (Safari keeps a Secure one only over
// https) gets a 401 right after a good login: the form says so instead of
// showing itself again without a word.
test('Login says when the browser did not keep the session', async () => {
  fetchStub({
    'GET /api/v1/auth/me': unauthenticated,
    'GET /api/v1/settings': unauthenticated,
    'POST /api/v1/auth/login': () => json(200, { login: 'oncall', name: 'On Call' }),
  });
  renderAt('/login');
  await signIn();
  expect((await screen.findByRole('alert')).textContent).toBe(
    'Signed in, but the browser did not keep the session cookie. Open alertdesk over https.',
  );
  expect(location()).toBe('/login');
});
