// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { safeHref } from '../lib/links';

// ExtLink links to href in a new tab when safeHref accepts it, else shows
// children as plain text.
export function ExtLink({ href, children }: { href?: string; children: ReactNode }) {
  const safe = safeHref(href);
  if (!safe) {
    return children;
  }
  return (
    <a href={safe} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}

// Linkified shows untrusted text as text, with its http(s) URLs as links. A
// URL ends at whitespace, without the punctuation it ends with: "(see
// https://example.com/r)." links https://example.com/r.
export function Linkified({ text }: { text: string }) {
  // split with a group: odd items are the URLs.
  const parts = text.split(/(https?:\/\/\S*[^\s.,;:!?)\]])/);
  return (
    <span className="text">
      {parts.map((p, i) =>
        i % 2 ? (
          <ExtLink key={i} href={p}>
            {p}
          </ExtLink>
        ) : (
          p
        ),
      )}
    </span>
  );
}

// Clamp shows children cut to lines lines, with a button to show them all
// when they do not fit.
// ponytail: measured on render, not on resize; add a ResizeObserver if a
// narrowed window must grow the button.
export function Clamp({ lines, children }: { lines: number; children: ReactNode }) {
  const { t } = useTranslation();
  const ref = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const [overflows, setOverflows] = useState(false);
  useLayoutEffect(() => {
    const el = ref.current;
    if (el && !open) {
      setOverflows(el.scrollHeight > el.clientHeight);
    }
  }, [children, open]);
  return (
    <div>
      <div ref={ref} className={open ? undefined : 'clamp'} style={{ WebkitLineClamp: lines }}>
        {children}
      </div>
      {overflows && (
        <button type="button" className="more" aria-expanded={open} onClick={() => setOpen(!open)}>
          {t(open ? 'text.less' : 'text.more')}
        </button>
      )}
    </div>
  );
}

// LabelPair is a label, or a matcher with op, as its name, operator and
// value, each in its own element so the name reads apart from the value.
// Copied, it reads name=value, the way a query writes it.
export function LabelPair({ name, op = '=', value }: { name: string; op?: string; value: string }) {
  return (
    <>
      <span className="label-name">{name}</span>
      <span className="label-op">{op}</span>
      <span className="label-value">{value}</span>
    </>
  );
}
