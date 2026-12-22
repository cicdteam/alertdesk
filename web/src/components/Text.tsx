// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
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

// marks finds **bold** and `code`, all the markup rule authors use that is
// read here; the rest stays text.
const marks = /(\*\*[^*\n]+\*\*|`[^`\n]+`)/;

// plain is text without its marks, for a title.
export function plain(text: string): string {
  return text.replace(/\*\*([^*\n]+)\*\*|`([^`\n]+)`/g, '$1$2');
}

// Linkified shows untrusted text as text, its marks as elements and its
// http(s) URLs as links. A
// URL ends at whitespace, without the punctuation it ends with: "(see
// https://example.com/r)." links https://example.com/r.
export function Linkified({ text }: { text: string }) {
  // split with a group: odd items are the matches.
  return (
    <span className="text">
      {text.split(marks).map((p, i) =>
        i % 2 === 0 ? (
          <Fragment key={i}>{links(p)}</Fragment>
        ) : p.startsWith('`') ? (
          <code key={i}>{p.slice(1, -1)}</code>
        ) : (
          <b key={i}>{links(p.slice(2, -2))}</b>
        ),
      )}
    </span>
  );
}

function links(text: string): ReactNode[] {
  return text.split(/(https?:\/\/\S*[^\s.,;:!?)\]*`])/).map((p, i) =>
    i % 2 ? (
      <ExtLink key={i} href={p}>
        {p}
      </ExtLink>
    ) : (
      p
    ),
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
