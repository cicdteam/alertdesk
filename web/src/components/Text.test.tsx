// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { Clamp, ExtLink, Linkified } from './Text';

beforeEach(async () => {
  await initI18n('en');
});

test('Linkified links only http(s) URLs and renders the rest as text', () => {
  const text = 'see https://wiki.example.com/r and javascript:alert(1) <b>x</b>';
  const { container } = render(<Linkified text={text} />);
  const links = container.querySelectorAll('a');
  expect(links.length).toBe(1);
  expect([links[0]?.getAttribute('href'), links[0]?.textContent]).toEqual([
    'https://wiki.example.com/r',
    'https://wiki.example.com/r',
  ]);
  expect([links[0]?.target, links[0]?.rel]).toEqual(['_blank', 'noopener noreferrer']);
  expect(container.querySelector('b')).toBe(null);
  expect(container.textContent).toBe(text);
});

test('Linkified leaves trailing punctuation out of a URL', () => {
  const text = '(see https://wiki.example.com/r). And https://example.com/a?b=1, ok';
  const { container } = render(<Linkified text={text} />);
  expect([...container.querySelectorAll('a')].map((a) => a.getAttribute('href'))).toEqual([
    'https://wiki.example.com/r',
    'https://example.com/a?b=1',
  ]);
  expect(container.textContent).toBe(text);
});

test('ExtLink of an unsafe URL is plain text', () => {
  const { container } = render(<ExtLink href="javascript:alert(1)">runbook</ExtLink>);
  expect(container.querySelector('a')).toBe(null);
  expect(container.textContent).toBe('runbook');
});

test('Clamp offers more and less when the text overflows', async () => {
  vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(100);
  vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(40);
  render(<Clamp lines={2}>long text</Clamp>);
  expect(screen.getByRole('button', { name: 'more' }).getAttribute('aria-expanded')).toBe('false');
  await userEvent.click(screen.getByRole('button', { name: 'more' }));
  expect(screen.getByRole('button', { name: 'less' }).getAttribute('aria-expanded')).toBe('true');
  await userEvent.click(screen.getByRole('button', { name: 'less' }));
  expect(screen.getByRole('button', { name: 'more' }).getAttribute('aria-expanded')).toBe('false');
});

test('Clamp has no button when the text fits', () => {
  render(<Clamp lines={2}>short</Clamp>);
  expect(screen.queryByRole('button')).toBe(null);
});
