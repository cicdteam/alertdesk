// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { safeHref } from '../lib/links';
import { inner, marks, urls } from '../lib/marks';
import { CopyButton } from './ShareButton';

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

// linked is text with its URLs as links.
function linked(text: string): ReactNode[] {
  // split with a group: odd items are the URLs.
  return text.split(urls).map((p, i) =>
    i % 2 ? (
      <ExtLink key={i} href={p}>
        {p}
      </ExtLink>
    ) : (
      p
    ),
  );
}

// Linkified shows untrusted text as text, with its http(s) URLs as links.
export function Linkified({ text }: { text: string }) {
  return <span className="text">{linked(text)}</span>;
}

// RuleText is Linkified for the text of a rule, untrusted too: its marks show
// as elements, a command among them (code of several words) with a button
// that copies it.
export function RuleText({ text }: { text: string }) {
  return (
    <span className="text">
      {text.split(marks).map((p, i) => {
        if (i % 2 === 0 || p.startsWith('http')) {
          return <Fragment key={i}>{linked(p)}</Fragment>;
        }
        const shown = inner(p);
        return p.startsWith('*') ? (
          <b key={i}>{linked(shown)}</b>
        ) : (
          <Fragment key={i}>
            <code>{shown}</code>
            {/\s/.test(shown) && (
              <>
                {' '}
                <CopyButton className="more" make={() => shown} label="text.copy" what="text.command" />
              </>
            )}
          </Fragment>
        );
      })}
    </span>
  );
}

// Clamp shows children cut to lines lines, with a button to show them all
// when they do not fit.
// ponytail: measured on render and as a font loads, not on resize; add a ResizeObserver if a
// narrowed window must grow the button.
export function Clamp({ lines, children }: { lines: number; children: ReactNode }) {
  const { t } = useTranslation();
  const ref = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  const [overflows, setOverflows] = useState(false);
  useLayoutEffect(() => {
    const el = ref.current;
    if (!el || open) {
      return;
    }
    const measure = () => setOverflows(el.scrollHeight > el.clientHeight);
    measure();
    // jsdom has no fonts.
    document.fonts?.addEventListener('loadingdone', measure);
    return () => document.fonts?.removeEventListener('loadingdone', measure);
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
