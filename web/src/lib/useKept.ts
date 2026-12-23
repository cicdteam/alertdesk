// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect, useLayoutEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react';
import { useLocation, useNavigationType } from 'react-router';

// What the pages last left in the browser's history held, by the key of
// their entry. Only in memory: a reload starts over.
const entries = new Map<string, Map<string, unknown>>();
const maxEntries = 10;

function keep(key: string, name: string, value: unknown) {
  const entry = entries.get(key) ?? new Map<string, unknown>();
  entry.set(name, value);
  // The latest is the last, so the first is the one to drop.
  entries.delete(key);
  entries.set(key, entry);
  if (entries.size > maxEntries) {
    entries.delete(entries.keys().next().value as string);
  }
}

// forgetKept drops it all: the next user of the tab must not see it.
export function forgetKept() {
  entries.clear();
}

// useKept is useState whose value comes back with Back and Forward: it is
// kept under name in the entry of the browser's history. A page opened anew
// has a new entry and starts from initial.
export function useKept<T>(name: string, initial: T): [T, Dispatch<SetStateAction<T>>] {
  const { key } = useLocation();
  const [value, setValue] = useState<T>(() => (entries.get(key)?.get(name) as T | undefined) ?? initial);
  const replaced = useNavigationType() === 'REPLACE';
  const last = useRef(key);
  useEffect(() => {
    // Back never comes to a replaced entry, and each change of a filter makes
    // one: they must not push out the entries it does come to.
    if (replaced && last.current !== key) {
      entries.delete(last.current);
    }
    last.current = key;
    keep(key, name, value);
  }, [key, name, value, replaced]);
  return [value, setValue];
}

// useKeptScroll scrolls the page to where it was left, for a component that
// renders its content from useKept at once: without it there is nothing to
// scroll yet. The browser restores the scroll of the other pages, such as
// Back from a hash of the card; of this one it would do so too early.
export function useKeptScroll() {
  const { key } = useLocation();
  // A layout effect: it is undone while the page that is left still stands.
  useLayoutEffect(() => {
    history.scrollRestoration = 'manual';
    const y = entries.get(key)?.get('scroll') as number | undefined;
    // The top too: the page that was left may be scrolled.
    if (y !== undefined) {
      window.scrollTo(0, y);
    }
    return () => {
      keep(key, 'scroll', window.scrollY);
      history.scrollRestoration = 'auto';
    };
  }, [key]);
}
