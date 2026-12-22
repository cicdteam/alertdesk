// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, expect, test, vi } from 'vitest';
import { initI18n } from '../i18n';
import { plain } from '../lib/marks';
import { Clamp, ExtLink, Linkified, RuleText } from './Text';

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

// The first text of a visit shows in a fallback font until the web font loads,
// and may outgrow its lines then.
test('Clamp measures again once a font has loaded', () => {
  const fonts = new EventTarget();
  Object.defineProperty(document, 'fonts', { value: fonts, configurable: true });
  try {
    const height = vi.spyOn(HTMLElement.prototype, 'scrollHeight', 'get').mockReturnValue(40);
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(40);
    const off = vi.spyOn(fonts, 'removeEventListener');
    const { unmount } = render(<Clamp lines={2}>long text</Clamp>);
    expect(screen.queryByRole('button')).toBe(null);
    height.mockReturnValue(100);
    act(() => void fonts.dispatchEvent(new Event('loadingdone')));
    expect(screen.getByRole('button', { name: 'more' })).toBeTruthy();
    unmount();
    expect(off).toHaveBeenCalledTimes(1);
  } finally {
    Reflect.deleteProperty(document, 'fonts');
  }
});

// A comment of a silence is no markup: its author meant what is written.
test('Linkified keeps the marks of a text as written', () => {
  const { container } = render(<Linkified text="mute **all** of `shop-*`" />);
  expect(container.innerHTML).toBe('<span class="text">mute **all** of `shop-*`</span>');
});

const texts = (container: HTMLElement, tag: string) =>
  [...container.querySelectorAll(tag)].map((el) => el.textContent);

test('RuleText shows **bold** and `code` as elements, and no other markup', () => {
  const text = 'Pod **shop/api-1**: see `--limit=**x**`, <b>no</b> `https://x.example.com`';
  const { container } = render(<RuleText text={text} />);
  expect(texts(container, 'b')).toEqual(['shop/api-1']);
  expect(texts(container, 'code')).toEqual(['--limit=**x**', 'https://x.example.com']);
  expect(container.textContent).toContain('<b>no</b>');
  expect(screen.queryByRole('link')).toBe(null);
  expect(plain(text)).toBe('Pod shop/api-1: see --limit=**x**, <b>no</b> https://x.example.com');
});

test('RuleText takes for no mark what is none', () => {
  for (const text of ['2 ** 3 ** 4', 'a ** b', '****', 'one ` tick', '**not\nclosed**', '** no **']) {
    const { container, unmount } = render(<RuleText text={text} />);
    expect(container.querySelector('b, code')).toBe(null);
    expect(container.textContent).toBe(text);
    expect(plain(text)).toBe(text);
    unmount();
  }
});

test('RuleText links its URLs, in bold too, and breaks none at a mark', () => {
  const text = '**see https://r.example.com/a** or https://r.example.com/x**y**z.';
  render(<RuleText text={text} />);
  expect(screen.getAllByRole('link').map((a) => a.getAttribute('href'))).toEqual([
    'https://r.example.com/a',
    'https://r.example.com/x**y**z',
  ]);
  expect(plain(text)).toBe('see https://r.example.com/a or https://r.example.com/x**y**z.');
});

// One word is selected with a double click, a command is not.
test('RuleText copies a command, and offers no button for a single word', async () => {
  const user = userEvent.setup();
  const { container } = render(<RuleText text="Try `ping`, then `kubectl -n shop logs api-1`." />);
  expect(container.textContent).toContain('api-1 copy.');
  await user.click(screen.getByRole('button', { name: 'copy' }));
  expect(await navigator.clipboard.readText()).toBe('kubectl -n shop logs api-1');
  expect(screen.getByRole('status').textContent).toBe('Copied');
  expect(container.textContent).toContain('copy Copied.');
  expect(texts(container, 'code')).toEqual(['ping', 'kubectl -n shop logs api-1']);
});
