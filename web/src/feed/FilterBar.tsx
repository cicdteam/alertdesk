// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { CopyLink, ShareButton } from '../components/ShareButton';
import { feedUrl, ranges, type FeedFilters, type Range } from '../lib/feedUrl';
import { formatDuration, formatTime } from '../lib/format';
import { filterParts, partText, shareFeedText, shareFeedUrl, startedText } from '../lib/share';

// TextFilter is a text input that applies its value on Enter or 500 ms
// after typing stops; an empty value applies as undefined.
function TextFilter({
  label,
  value,
  onApply,
}: {
  label: string;
  value: string;
  onApply: (v: string | undefined) => void;
}) {
  const [text, setText] = useState(value);
  const [seen, setSeen] = useState(value);
  if (seen !== value) {
    // The URL changed under the input.
    setSeen(value);
    setText(value);
  }
  const apply = useRef(onApply);
  useEffect(() => {
    apply.current = onApply;
  });
  useEffect(() => {
    if (text === value) {
      return;
    }
    const id = setTimeout(() => apply.current(text || undefined), 500);
    return () => clearTimeout(id);
  }, [text, value]);
  return (
    <label>
      {label}{' '}
      <input
        type="search"
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Enter') {
            apply.current(text || undefined);
          }
        }}
      />
    </label>
  );
}

// FilterBar sets the feed's filters, each change into the URL: a chip of
// each filter, a panel of the filters, then the grouping, the silenced and
// inhibited switches, the count of the silenced alerts hidden and the
// actions. On phones the filters, the switches and the actions sit in a
// drawer behind a button that counts the filters. A filter with a control
// shows its chip only there, with the drawer closed (styles.css).
export function FilterBar({
  f,
  set,
  clusters,
  order,
  paused,
  onPause,
  silencedHidden,
}: {
  f: FeedFilters;
  set: (patch: FeedFilters) => void;
  clusters: string[];
  order: string[];
  paused: boolean;
  onPause: () => void;
  silencedHidden: number;
}) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false); // the drawer on phones
  const severity = f.severity ?? [];
  const started = startedText(f, t);
  const fixed = f.from || f.to || started; // a window instead of a range
  const parts = filterParts(f, t);
  return (
    <div className={open ? 'panel filterbar open' : 'panel filterbar'}>
      <button type="button" className="filters-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
        {parts.length ? t('feed.filtersCount', { count: parts.length }) : t('feed.filters')}
      </button>
      {parts.length > 0 && (
        <div className="chips">
          {parts.map((p, i) => {
            const text = partText(p);
            return (
              <span key={i} className={p.control ? 'chip control' : 'chip'}>
                {text}
                <button type="button" aria-label={t('feed.remove', { what: text })} onClick={() => set(p.remove)}>
                  x
                </button>
              </span>
            );
          })}
        </div>
      )}
      <div className="filters">
        <label>
          {t('feed.cluster')}{' '}
          <select value={f.cluster ?? ''} onChange={(e) => set({ cluster: e.target.value || undefined })}>
            <option value="">{t('feed.all')}</option>
            {[...new Set(f.cluster ? [...clusters, f.cluster] : clusters)].map((c) => (
              <option key={c}>{c}</option>
            ))}
          </select>
        </label>
        <label>
          {t('feed.status')}{' '}
          <select
            value={f.status ?? ''}
            onChange={(e) => set({ status: (e.target.value || undefined) as FeedFilters['status'] })}
          >
            <option value="">{t('feed.all')}</option>
            <option value="firing">{t('status.firing')}</option>
            <option value="resolved">{t('status.resolved')}</option>
          </select>
        </label>
        <label>
          {t('feed.range')}{' '}
          <select
            value={fixed ? '' : (f.range ?? '24h')}
            onChange={(e) =>
              set({
                range: e.target.value as Range,
                from: undefined,
                to: undefined,
                started_from: undefined,
                started_to: undefined,
              })
            }
          >
            {fixed && (
              <option value="">
                {[
                  f.from || f.to
                    ? t('feed.window', { from: f.from ? formatTime(f.from) : '', to: f.to ? formatTime(f.to) : '' })
                    : f.range && formatDuration(ranges[f.range]), // a range kept beside a start window
                  started,
                ]
                  .filter(Boolean)
                  .join(', ')}
              </option>
            )}
            {Object.entries(ranges).map(([r, ms]) => (
              <option key={r} value={r}>
                {formatDuration(ms)}
              </option>
            ))}
          </select>
        </label>
        <TextFilter label={t('feed.search')} value={f.q ?? ''} onApply={(q) => set({ q })} />
        <TextFilter label={t('feed.node')} value={f.node ?? ''} onApply={(node) => set({ node })} />
        <fieldset>
          <legend>{t('feed.severity')}</legend>
          {[...order, '?'].map((b) => (
            <label key={b}>
              <input
                type="checkbox"
                checked={severity.includes(b)}
                onChange={(e) =>
                  set({ severity: e.target.checked ? [...severity, b] : severity.filter((s) => s !== b) })
                }
              />
              {b}
            </label>
          ))}
        </fieldset>
      </div>
      <div className="filters-foot">
        <fieldset className="grouping">
          <legend>{t('feed.grouping')}</legend>
          <span className="segments">
            {(['app', 'alert', 'none'] as const).map((g) => (
              <button key={g} type="button" aria-pressed={(f.group ?? 'app') === g} onClick={() => set({ group: g })}>
                {t(`feed.group.${g}`)}
              </button>
            ))}
          </span>
        </fieldset>
        <label className="drawer">
          <input type="checkbox" checked={!!f.silenced} onChange={(e) => set({ silenced: e.target.checked })} />
          {t('feed.silenced')}
        </label>
        <label className="drawer">
          <input type="checkbox" checked={!!f.inhibited} onChange={(e) => set({ inhibited: e.target.checked })} />
          {t('feed.inhibited')}
        </label>
        {!f.silenced && silencedHidden > 0 && (
          <button type="button" onClick={() => set({ silenced: true })}>
            {t('feed.silencedHidden', { count: silencedHidden })}
          </button>
        )}
        <span className="actions drawer">
          <button type="button" onClick={onPause}>
            {paused ? t('feed.resume') : t('feed.pause')}
          </button>
          {/* Keyed by the filters: what was shared under others is gone. */}
          <Fragment key={feedUrl(f)}>
            <CopyLink make={() => shareFeedUrl(f, location.origin, new Date())} />
            <ShareButton make={() => shareFeedText(f, location.origin, new Date(), t)} />
          </Fragment>
        </span>
      </div>
    </div>
  );
}
