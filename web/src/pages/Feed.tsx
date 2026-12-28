// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Fragment, memo, useEffect, useMemo, useState, useSyncExternalStore } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useLocation, useNavigate } from 'react-router';
import { getJSON } from '../api/client';
import type { Alert, Page } from '../api/types';
import { SeverityBadge, StatusBadge } from '../components/Badges';
import { Freshness, LoadFailed } from '../components/Freshness';
import { SilenceButton } from '../components/SilenceButton';
import { SkipLink } from '../components/SkipLink';
import { FilterBar } from '../feed/FilterBar';
import {
  appName,
  flapping,
  groupAlerts,
  keepUnchanged,
  subject,
  unsilenced,
  type Group,
  type GroupMode,
} from '../lib/feed';
import { apiQuery, feedUrl, parseFeed, type FeedFilters } from '../lib/feedUrl';
import { formatDuration, formatTime } from '../lib/format';
import { hintParts, hintTitle } from '../lib/hint';
import { endText } from '../lib/share';
import { type ClusterState, useClusterStates } from '../lib/useClusterStates';
import { useKept, useKeptScroll } from '../lib/useKept';
import { usePoll } from '../lib/usePoll';
import { useTitle } from '../lib/useTitle';
import { useSession } from '../session';
import { SilenceDialog } from '../silence/SilenceDialog';

type States = Record<string, ClusterState>;

// Silencing is the alert a silence dialog starts from and its preset.
type Silencing = { alert: Alert; preset: 'alert' | 'app' | 'deployment' | 'node' };

// shownRows is how many rows an open group shows until asked for the rest.
const shownRows = 5;

// AlertRow is one alert: its start, severity, a link to its card, what it
// is about, the reason, its status (in a list of firing alerts alone only
// what it tells beyond that), whether it flaps and, while it fires and with
// the right, a Silence of it alone. Memoized: a poll answer keeps the objects
// of unchanged alerts, so their rows do not render again. Grouped by alert or
// not grouped, no header names the cluster and the app, so the object names
// them.
const AlertRow = memo(function AlertRow({
  a,
  state,
  mode,
  order,
  allFiring,
  flap,
  onSilence,
}: {
  a: Alert;
  state?: ClusterState;
  mode: GroupMode;
  order: string[];
  allFiring: boolean;
  flap: boolean; // may say that a flaps: no row of it stands above
  onSilence: (s: Silencing) => void;
}) {
  const { t } = useTranslation();
  const { me, settings } = useSession();
  const { can_silence } = me;
  const where = subject(a, settings.reporter_containers)?.[1];
  const app = appName(a.app, a.labels.namespace);
  // Each part wraps as a whole while it fits the cell (styles.css).
  const object = (mode === 'app' ? [where || app] : [a.cluster, app, where]).filter(Boolean);
  const reason = [
    ...hintParts(a.hint, a.starts_at, t),
    t('snapshot.line', { status: t(`snapshot.${a.snapshot_status}`) }),
  ].join(' | ');
  return (
    <tr>
      <td className="mono">{formatTime(a.starts_at)}</td>
      <td>
        <SeverityBadge severity={a.severity} order={order} />
      </td>
      <th scope="row">
        <Link to={`/a/${a.id}`}>{a.alertname}</Link>
      </th>
      <td className="mono">
        {object.map((p, i) => (
          <Fragment key={i}>
            {i > 0 && ' '}
            <span className="part">{p}</span>
          </Fragment>
        ))}
      </td>
      <td className="hint muted" title={hintTitle(a.hint, t)}>
        {reason}
      </td>
      <td className="status">
        <StatusBadge alert={a} cluster={state} allFiring={allFiring} />
        {a.status === 'resolved' && <span>{endText(a, t)}</span>}
        {flap && flapping(a) > 0 && <span className="badge notice">{t('feed.flap', { n: flapping(a) })}</span>}
      </td>
      <td className="act">
        {/* Without pod, node and app the label ends at the alertname. */}
        {can_silence && unsilenced(a) && (
          <SilenceButton
            label={t('feed.silenceRow', { alertname: a.alertname, where: where || app }).trim()}
            onClick={() => onSilence({ alert: a, preset: 'alert' })}
          />
        )}
      </td>
    </tr>
  );
});

// columns are the columns of the rows of a group, in order.
const columns = ['time', 'severity', 'alert', 'object', 'reason', 'status', 'action'];

// groupLink is the feed f narrowed to the group g of mode, undefined for an
// app group without app or node.
function groupLink(f: FeedFilters, g: Group, mode: GroupMode): string | undefined {
  const [first] = g.rows;
  if (mode !== 'app') {
    return feedUrl({ ...f, alertname: g.title });
  }
  if (first?.app) {
    const namespace = first.labels.namespace;
    return feedUrl({
      ...f,
      cluster: first.cluster,
      app: first.app,
      ...(namespace && { labels: { ...f.labels, namespace } }),
    });
  }
  return first?.node ? feedUrl({ ...f, cluster: first.cluster, node: first.node }) : undefined;
}

// GroupView is a group as a panel: its header and, when open, a table of its
// first rows, all of them once asked. Without grouping it is the row of its
// alert alone: no header repeats it, and it never folds.
function GroupView({
  f,
  g,
  mode,
  open,
  onToggle,
  all,
  onAll,
  order,
  states,
  onSilence,
}: {
  f: FeedFilters;
  g: Group;
  mode: GroupMode;
  open: boolean;
  onToggle: () => void;
  all: boolean;
  onAll: () => void;
  order: string[];
  states: States;
  onSilence: (s: Silencing) => void;
}) {
  const { t } = useTranslation();
  const { can_silence } = useSession().me;
  const [first] = g.rows;
  const rows = all ? g.rows : g.rows.slice(0, shownRows);
  const link = groupLink(f, g, mode);
  // An app group whose rows to silence are of one deployment, as their
  // snapshots found it, is silenced whole.
  const loud = g.rows.filter(unsilenced);
  const [next] = loud;
  const ofDeployment = mode === 'app' ? loud.filter((a) => a.deployment) : [];
  const [whole] = new Set(ofDeployment.map((a) => a.deployment)).size === 1 ? ofDeployment : [];
  // Else the app or node preset of a row is the group key when the group holds
  // one alertname; with more it would silence only one of them. The app
  // preset matches the namespace too: an app without one has none. A group
  // with nothing firing, or all of it silenced, has nothing to silence, a user
  // without the right nothing to silence with.
  const preset =
    mode === 'app' && g.alertnames.length === 1 && first
      ? first.app
        ? first.labels.namespace && 'app'
        : first.node && 'node'
      : undefined;
  const flap =
    g.flap &&
    (g.flap.usualMs
      ? t('feed.flapUsual', { n: g.flap.count, usual: formatDuration(g.flap.usualMs) })
      : t('feed.flap', { n: g.flap.count }));
  return (
    // data-key and data-rows are read by the browser tests (e2e/crawl.spec.ts).
    <li className="panel" data-key={g.key} data-rows={g.rows.length}>
      {mode !== 'none' && (
        <div className="group">
          <button
            type="button"
            className="toggle"
            aria-expanded={open}
            aria-label={t('feed.rows', { title: g.title || t('feed.noApp') })}
            onClick={onToggle}
          >
            {open ? '-' : '+'}
          </button>
          <SeverityBadge severity={g.worst} order={order} />
          {/* Only an app group goes without a title: neither app nor node. */}
          <h2>{link ? <Link to={link}>{g.title}</Link> : t('feed.noApp')}</h2>
          {mode === 'app' && first && (
            <>
              <span className="muted">{first.cluster}</span>
              <span>{g.alertnames.map((n) => (n.count > 1 ? `${n.name} x${n.count}` : n.name)).join(', ')}</span>
            </>
          )}
          <span>{t('feed.counts', { firing: g.firing, resolved: g.resolved })}</span>
          {flap && <span className="badge notice">{flap}</span>}
          {can_silence && whole && (
            <SilenceButton
              end
              label={t('dashboard.silenceDeployment', { name: whole.deployment })}
              onClick={() => onSilence({ alert: whole, preset: 'deployment' })}
            />
          )}
          {can_silence && !whole && next && preset && (
            <SilenceButton
              end
              label={t('feed.silenceGroup', { title: g.title })}
              onClick={() => onSilence({ alert: next, preset })}
            />
          )}
        </div>
      )}
      {open && (
        <>
          <div className="scroll">
            <table className="t">
              <thead>
                <tr>
                  {columns.map((c) => (
                    <th key={c} scope="col">
                      <span className="sr-only">{t(`feed.col.${c}`)}</span>
                    </th>
                  ))}
                </tr>
              </thead>
              <tbody>
                {rows.map((a, i) => (
                  <AlertRow
                    key={a.id}
                    a={a}
                    state={states[a.cluster]}
                    mode={mode}
                    order={order}
                    allFiring={f.status === 'firing'}
                    flap={rows.findIndex((r) => r.fingerprint === a.fingerprint && r.source === a.source) === i}
                    onSilence={onSilence}
                  />
                ))}
              </tbody>
            </table>
          </div>
          {rows.length < g.rows.length && (
            <button type="button" className="all-rows" onClick={onAll}>
              {t('feed.more', { n: g.rows.length - rows.length })}
            </button>
          )}
        </>
      )}
    </li>
  );
}

// View is what the list shows: a poll answer, kept objects of unchanged
// alerts, and the resolved pages loaded after it.
type View = { page: Page; at: Date; items: Alert[]; cursor: string; more: boolean };

function shown(v: View | undefined, page: Page, at: Date): View {
  return { page, at, items: keepUnchanged(v?.items ?? [], page.items), cursor: page.next_cursor, more: false };
}

// caughtUp is v brought up to date with the answer page without a new row:
// its rows as they are now, less those that left the list. Of a missing row
// the answer tells only when it holds all of its kind: the firing ones unless
// truncated, the resolved ones, those of later pages too, when it has no next
// page. The totals leave out the new rows too.
function caughtUp(v: View, page: Page, at: Date): View {
  const now = new Map(page.items.map((a) => [a.id, a]));
  const left = (a: Alert) => !now.has(a.id) && !(a.status === 'firing' ? page.truncated : page.next_cursor);
  const items = keepUnchanged(
    v.items,
    v.items.filter((a) => !left(a)).map((a) => now.get(a.id) ?? a),
  );
  const ids = new Set(items.map((a) => a.id));
  const fresh = page.items.filter((a) => !ids.has(a.id));
  const firing = fresh.filter((a) => a.status === 'firing').length;
  return {
    ...v,
    at,
    items,
    page: {
      ...page,
      items: page.items.filter((a) => ids.has(a.id)),
      firing: page.firing - firing,
      resolved: page.resolved - (fresh.length - firing),
    },
  };
}

function subscribeScroll(fn: () => void): () => void {
  window.addEventListener('scroll', fn, { passive: true });
  return () => window.removeEventListener('scroll', fn);
}

// scrolledDown is true once the top of the list is out of sight.
const scrolledDown = () => window.scrollY > 200;

// changed reports whether the poll answer next differs from the shown prev.
// Totals that moved alone are no change: the list would show the same rows.
function changed(prev: Page, next: Page): boolean {
  const old = prev.items;
  return (
    next.truncated !== prev.truncated ||
    next.silenced_hidden !== prev.silenced_hidden ||
    next.items.length !== old.length ||
    keepUnchanged(old, next.items).some((a, i) => a !== old[i])
  );
}

// FeedList polls the alerts of f and shows them grouped. A group is open
// without grouping, else as the user left it in overrides, else when it has
// firing rows. While paused, scrolled down, with a group the user opened,
// more pages loaded or a silence dialog open it keeps the list as it is and
// offers a changed answer as "N new" or "Show the update". Back brings it as
// it was left, and the first answer then brings the rows it has up to date:
// the user may have silenced one on its card. It tells onSilencedHidden how
// many silenced alerts the shown answer left out.
function FeedList({
  f,
  mode,
  paused: userPaused,
  overrides,
  onToggle,
  onSilencedHidden,
  states,
  order,
}: {
  f: FeedFilters;
  mode: GroupMode;
  paused: boolean;
  overrides: ReadonlyMap<string, boolean>;
  onToggle: (key: string, open: boolean) => void;
  onSilencedHidden: (n: number) => void;
  states: States;
  order: string[];
}) {
  const { t } = useTranslation();
  // The list is keyed by its filters, so here f changes only in its grouping.
  // The path is built at each request: the start of a range moves with time.
  const [path] = useState(() => () => `/api/v1/alerts?${apiQuery(f, new Date())}`);
  const { data, error, updatedAt, offline, reload } = usePoll<Page>(path);
  const [view, setView] = useKept<View | undefined>('view', undefined);
  const [back, setBack] = useState(view !== undefined);
  useKeptScroll();
  // The groups showing all their rows.
  const [all, setAll] = useKept<ReadonlySet<string>>('all', new Set());
  const [loading, setLoading] = useState(false);
  const [moreFailed, setMoreFailed] = useState(false);
  const scrolled = useSyncExternalStore(subscribeScroll, scrolledDown);
  const [silencing, setSilencing] = useState<Silencing>();
  const groups = useMemo(() => (view ? groupAlerts(view.items, mode, order) : []), [view, mode, order]);
  // Only a shown group the user opened pauses: the groups with firing rows
  // are open by default, and pausing for them would keep the list still.
  const paused =
    userPaused || scrolled || view?.more || silencing !== undefined || groups.some((g) => overrides.get(g.key));
  if (data && data !== view?.page && (!paused || !view || (back && !userPaused))) {
    const at = updatedAt ?? new Date();
    setBack(false);
    setView(paused && view ? caughtUp(view, data, at) : shown(view, data, at));
  }
  const ids = useMemo(() => new Set(view?.items.map((a) => a.id)), [view]);
  const hidden = view?.page.silenced_hidden ?? 0;
  useEffect(() => onSilencedHidden(hidden), [hidden, onSilencedHidden]);
  // Only while paused does a shown view hold an older answer than data.
  const held = useMemo(() => !!data && !!view && data !== view.page && changed(view.page, data), [data, view]);
  if (!view) {
    return error ? <LoadFailed onRetry={reload} /> : null;
  }
  const fresh = held && data ? data.items.filter((a) => !ids.has(a.id)).length : 0;

  const showNew = () => {
    if (data) {
      setView(shown(view, data, updatedAt ?? new Date()));
      window.scrollTo(0, 0);
    }
  };
  const loadMore = () => {
    const { cursor } = view;
    const q = apiQuery(f, new Date());
    q.set('cursor', cursor);
    setLoading(true);
    setMoreFailed(false);
    getJSON<Page>(`/api/v1/alerts?${q}`).then(
      (p) => {
        setLoading(false);
        // A newer answer shown meanwhile has its own cursor.
        setView((v) => {
          if (!v || v.cursor !== cursor) {
            return v;
          }
          const have = new Set(v.items.map((a) => a.id));
          const items = [...v.items, ...p.items.filter((a) => !have.has(a.id))];
          return { ...v, items, cursor: p.next_cursor, more: true };
        });
      },
      () => {
        setLoading(false);
        setMoreFailed(true);
      },
    );
  };

  return (
    <>
      <Freshness updatedAt={view.at} offline={offline} failed={!!error} onRetry={reload} />
      {held && (
        <button type="button" className="fresh" onClick={showNew}>
          {fresh > 0 ? t('feed.new', { count: fresh }) : t('feed.update')}
        </button>
      )}
      {view.page.truncated && <p className="notice banner">{t('feed.truncated')}</p>}
      {/* The totals of the answer shown: the resolved rows come by pages. */}
      <p className="muted">
        {groups.length === 0
          ? t('feed.empty')
          : f.status
            ? t(`feed.total.${f.status}`, { n: view.page[f.status] })
            : t('feed.counts', { firing: view.page.firing, resolved: view.page.resolved })}
      </p>
      <ul className="groups">
        {groups.map((g) => {
          const open = mode === 'none' || (overrides.get(g.key) ?? g.firing > 0);
          return (
            <GroupView
              key={g.key}
              f={f}
              g={g}
              mode={mode}
              open={open}
              onToggle={() => onToggle(g.key, !open)}
              all={all.has(g.key)}
              onAll={() => setAll((s) => new Set(s).add(g.key))}
              order={order}
              states={states}
              onSilence={setSilencing}
            />
          );
        })}
      </ul>
      {view.cursor && (
        <button type="button" disabled={loading} onClick={loadMore}>
          {t('feed.loadMore')}
        </button>
      )}
      {moreFailed && <p role="alert">{t('poll.failed')}</p>}
      {silencing && (
        <SilenceDialog
          alert={silencing.alert}
          preset={silencing.preset}
          onClose={() => setSilencing(undefined)}
          onDone={reload}
        />
      )}
    </>
  );
}

// Feed is the alert list: filters in the URL, grouped rows, live updates.
export function Feed() {
  const { t } = useTranslation();
  const { settings } = useSession();
  const { search } = useLocation();
  const navigate = useNavigate();
  const f = useMemo(() => parseFeed(new URLSearchParams(search)), [search]);
  useTitle(`${t('nav.alerts')} - alertdesk`);
  const states = useClusterStates();
  const [paused, setPaused] = useKept('paused', false);
  // The groups the user opened or closed, by key: they stay so across
  // filters and groupings.
  const [overrides, setOverrides] = useKept<ReadonlyMap<string, boolean>>('overrides', new Map());
  // The silenced alerts the shown list left out, for the filter bar.
  const [silencedHidden, setSilencedHidden] = useKept('silencedHidden', 0);
  const set = (patch: FeedFilters) => void navigate(feedUrl({ ...f, ...patch }), { replace: true });
  return (
    <div className="feed">
      <h1 className="sr-only">{t('nav.alerts')}</h1>
      <SkipLink to="alerts">{t('feed.skip')}</SkipLink>
      <FilterBar
        f={f}
        set={set}
        clusters={Object.keys(states)}
        order={settings.severity_order}
        paused={paused}
        onPause={() => setPaused(!paused)}
        silencedHidden={silencedHidden}
      />
      {paused && (
        <p className="notice banner" role="status">
          {t('feed.paused')}
        </p>
      )}
      <div id="alerts" tabIndex={-1}>
        <FeedList
          // A new filter is a new list; a new grouping arranges the same rows.
          key={feedUrl({ ...f, group: undefined })}
          f={f}
          mode={f.group ?? 'app'}
          paused={paused}
          overrides={overrides}
          onToggle={(key, open) => setOverrides((o) => new Map(o).set(key, open))}
          onSilencedHidden={setSilencedHidden}
          states={states}
          order={settings.severity_order}
        />
      </div>
    </div>
  );
}
