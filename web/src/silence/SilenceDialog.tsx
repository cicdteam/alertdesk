// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { TFunction } from 'i18next';
import { useEffect, useId, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, useLocation } from 'react-router';
import { ApiError, sendJSON } from '../api/client';
import type { Alert, Matcher, PresetsResponse, PreviewResponse } from '../api/types';
import { Modal } from '../components/ConfirmDialog';
import { formatDuration, formatTime, goDuration } from '../lib/format';
import { usePoll } from '../lib/usePoll';
import { useSession } from '../session';
import { Chips, hasExact, MatcherEditor, validMatchers } from './Matchers';
import { deploymentOf, earliestEnd, longestSilence, whereText, type halves } from './pair';
import { Preview, type Confirm } from './Preview';

// The durations offered, as Go writes them; those that would end past the
// maximum from now are not.
const durations = ['1h', '4h', '24h', '168h'];

// The longest comment in bytes, as internal/silence/rules.go has it.
const maxComment = 1000;

// errorText tells why a silence request failed. A 404 is a silence that is
// gone; silence_forbidden a user without the right to silence. The words of
// the server (a Go validation message for a 400) and of Alertmanager (a 502)
// are its title only. An error without a code is not of alertdesk but of a
// proxy in front of it, which knows nothing of the silence.
export function errorText(e: ApiError, t: TFunction): { text: string; title?: string } {
  if (e.code === 'silence_forbidden') {
    return { text: t('silence.forbidden') };
  }
  if (!e.code) {
    return { text: t('silence.failed') };
  }
  const detail = (e.body as { detail?: unknown } | undefined)?.detail;
  switch (e.status) {
    case 400:
      return { text: t('silence.refused'), title: e.code };
    case 404:
      return { text: t('silence.gone') };
    case 502:
      return { text: t('silence.amRefused'), title: typeof detail === 'string' ? detail : undefined };
    case 503:
      return { text: t('silence.unavailable') };
  }
  return { text: t('silence.failed') };
}

// localInput is d as the value of a datetime-local input.
function localInput(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

// merged is the preview of several silences created together. An alert that
// more than one of them matches counts once.
// ponytail: found among the first 20 of each, all that a preview lists.
function merged(all: PreviewResponse[]): PreviewResponse {
  const listed = all.flatMap((p) => p.alerts);
  const alerts = [...new Map(listed.map((a) => [JSON.stringify(a), a])).values()];
  return {
    matched: all.reduce((n, p) => n + p.matched, 0) - (listed.length - alerts.length),
    unanswered_peers: Math.max(...all.map((p) => p.unanswered_peers)),
    alerts,
    confirm_reasons: [...new Set(all.flatMap((p) => p.confirm_reasons))],
  };
}

// leftOutText names the labels of left_out. Which ones were dropped when the
// alert came in is not known.
function leftOutText(leftOut: string[], t: TFunction): string {
  const known = leftOut.filter((n) => n !== 'alertdesk_labels_trimmed');
  const names = known.join(', ');
  if (known.length === leftOut.length) {
    return t('silence.reasons.leftOut', { names });
  }
  return names ? t('silence.reasons.leftOutAndDropped', { names }) : t('silence.reasons.dropped');
}

const same = (a: Matcher[], b: Matcher[] | undefined) => JSON.stringify(a) === JSON.stringify(b);

type Props = {
  onClose: () => void;
  onDone?: (id?: string) => void; // id: of a silence extended or created, when known
} & (
  | { alert: Alert; preset?: 'alert' | 'app' | 'deployment' | 'node'; extend?: never }
  | { extend: ReturnType<typeof halves>; alert?: never; preset?: never }
);

// SilenceDialog creates a silence for alert from one of its presets (preset,
// else the first; a preset asked for but missing picks none, so that it never
// mutes something else), or extends the silences extend, one or the two of a
// deployment (halves), with their matchers: from their later end, never
// shortening one. It previews what valid matchers mute and asks
// to confirm a broad silence; it sends nothing the server would refuse for
// its matchers or its length. A preset that lacks labels of the alert mutes
// similar alerts too: it says so and asks to confirm that. A create that may have reached Alertmanager is
// never sent again by itself. The preset of a deployment is two silences, one
// for it and one for its pods (pods), with one end and comment: when only the
// first is created or extended the dialog goes on with the second alone.
export function SilenceDialog({ alert, preset, extend: extended, onClose, onDone }: Props) {
  const { t } = useTranslation();
  const { settings } = useSession();
  const { pathname } = useLocation();
  const blockedId = useId();
  const [extend, extendPods] = extended ?? [];
  const source = extended ? extended[0].source : alert.source;
  // The presets also tell the default and the longest duration; what is
  // extended has none.
  const p = usePoll<PresetsResponse>(alert ? `/api/v1/alerts/${alert.id}/silence` : null, { until: () => true });
  const ps = p.data;
  const loaded = !!extend || !!ps;
  const [matchers, setMatchers] = useState(extend?.matchers);
  const [pods, setPods] = useState(extendPods?.matchers);
  const [half, setHalf] = useState(false);
  const [edited, setEdited] = useState(false);
  const [preview, setPreview] = useState<{ data?: PreviewResponse; error?: ApiError }>();
  const [choice, setChoice] = useState<string>();
  const [until, setUntil] = useState('');
  const [comment, setComment] = useState(extend?.comment ?? '');
  // The reasons the user has confirmed: one that comes later asks again.
  const [agreed, setAgreed] = useState<string[]>([]);
  const [conflict, setConflict] = useState<Confirm>();
  const [sending, setSending] = useState(false);
  const [failure, setFailure] = useState<{ text: string; title?: string }>();
  const [mayExist, setMayExist] = useState(false);
  // Set on click, before a render could disable the button.
  const busy = useRef(false);
  // The end time shown moves with the clock.
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000);
    return () => clearInterval(id);
  }, []);

  if (ps && !matchers) {
    const first = preset ? ps.presets.find((x) => x.kind === preset) : ps.presets[0];
    setMatchers(first?.matchers ?? []);
    setPods(first?.pod_matchers);
  }
  const missing = !!ps && !!preset && !ps.presets.some((x) => x.kind === preset);
  const valid = !!matchers && validMatchers(matchers, !!extend);

  // Previewed at once, then 400 ms after the last change. Matchers the
  // server would refuse are not previewed: the form says to fix them.
  useEffect(() => {
    if (!matchers || !valid) {
      return;
    }
    let stale = false;
    const ask = (ms: Matcher[]) =>
      sendJSON<PreviewResponse>('POST', '/api/v1/silences/preview', { source, matchers: ms });
    const run = () =>
      Promise.all([ask(matchers), ...(pods ? [ask(pods)] : [])]).then(
        (answers) => {
          if (!stale) {
            setPreview({ data: merged(answers) });
          }
        },
        (e: unknown) => {
          if (!(e instanceof ApiError)) {
            throw e;
          }
          if (!stale) {
            setPreview({ error: e });
          }
        },
      );
    // ponytail: a stale answer is dropped, not aborted; sendJSON takes no signal.
    const timer = edited ? setTimeout(run, 400) : void run();
    return () => {
      stale = true;
      clearTimeout(timer);
    };
  }, [source, matchers, pods, edited, valid]);

  const change = (ms: Matcher[], ofPods?: Matcher[]) => {
    setMatchers(ms);
    setPods(ofPods);
    setEdited(true);
    setPreview(undefined);
    setConflict(undefined);
    setAgreed([]);
  };

  const max = ps ? goDuration(ps.max_duration) : longestSilence(settings);
  const maxText = formatDuration(max);
  // An extension counts from the silence's end, the later one of two, or from
  // now if it has ended since; the server takes an end at most max from now.
  const base = Math.max(now, ...(extended ?? []).map((s) => Date.parse(s.ends_at)));
  const offered = durations.filter((d) => base + goDuration(d) - now <= max);
  const dur = choice ?? (ps && offered.includes(ps.default_duration) ? ps.default_duration : (offered[0] ?? 'until'));
  // No duration fits below the maximum: the end field opens at the latest
  // end, not empty, once.
  if (loaded && !choice && offered.length === 0 && base - now < max) {
    setChoice('until');
    setUntil(localInput(new Date(now + max)));
  }
  const pick = (v: string) => {
    if (v === 'until' && !until) {
      setUntil(localInput(new Date(base + goDuration(dur))));
    }
    setChoice(v);
  };
  const end = dur !== 'until' ? new Date(base + goDuration(dur)) : until ? new Date(until) : undefined;
  const earliest = earliestEnd(extended ?? [], now);
  const commentBytes = new TextEncoder().encode(comment.trim()).length;

  const leftOut = (matchers && ps?.presets.find((x) => same(x.matchers, matchers))?.left_out) ?? [];
  const confirm: Confirm | undefined = conflict ?? preview?.data;
  // The reasons of the server and that of the dialog.
  const reasons = [...(confirm?.confirm_reasons ?? []), ...(leftOut.length ? ['left_out'] : [])];
  const understood = reasons.every((r) => agreed.includes(r));
  // blocked is the first reason the silence cannot be sent yet: the state of
  // the request, then the form from top to bottom.
  const blocked = !loaded
    ? t(p.error ? 'poll.failed' : 'silence.loading')
    : mayExist
      ? t('silence.mayExist')
      : sending
        ? t('silence.blocked.sending')
        : !matchers?.length
          ? t('silence.blocked.preset')
          : !valid || preview?.error?.ownStatus === 400
            ? // Only Alertmanager takes every silence, and what is extended has no editor.
              t(`silence.blocked.${!extend ? 'matchers' : hasExact(matchers) ? 'notTaken' : 'noExact'}`)
            : base - now >= max
              ? t('silence.blocked.maxed', { max: maxText })
              : !end
                ? t('silence.blocked.until')
                : end.getTime() > now + max
                  ? t('silence.blocked.tooLong', { max: maxText })
                  : end.getTime() < earliest
                    ? t('silence.blocked.notBefore', { time: formatTime(new Date(earliest).toISOString()) })
                    : !commentBytes
                      ? t('silence.blocked.comment')
                      : commentBytes > maxComment
                        ? t('silence.blocked.commentLong', { n: commentBytes, max: maxComment })
                        : !understood
                          ? t('silence.blocked.confirm')
                          : undefined;
  const ready = !blocked;

  const submit = () => {
    if (busy.current || !ready || !end) {
      return;
    }
    busy.current = true;
    setSending(true);
    setFailure(undefined);
    // A new silence of a set length runs from when the server gets it.
    const ends = extend || dur === 'until' ? { ends_at: end.toISOString() } : { duration: dur };
    // Alertmanager may replace what it updates: the old id sent again would
    // make a second silence.
    const send = (ms?: Matcher[], id?: string) =>
      sendJSON<{ id: string }>('POST', '/api/v1/silences', {
        source,
        ...(id && { id }),
        matchers: ms,
        ...ends,
        comment,
        confirmed: agreed.filter((r) => r !== 'left_out'),
      });
    const all = pods
      ? send(matchers, extend?.id).then(() => {
          setHalf(true);
          setMatchers(pods);
          setPods(undefined);
          return send(pods, extendPods?.id);
        })
      : send(matchers, (half ? extendPods : extend)?.id);
    all.then(
      ({ id }) => {
        onClose();
        onDone?.(id);
      },
      (e: unknown) => {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        setSending(false);
        const b = e.body as (Partial<Confirm> & { may_exist?: boolean }) | undefined;
        // A 403 (no right to silence) or a 404 (the silence to extend is
        // gone): nothing was written. A 502 or 503 of a proxy tells nothing.
        const refused =
          [400, 401, 403, 404, 409].includes(e.status) ||
          e.code === 'alertmanager' ||
          (e.code === 'alertmanager_unavailable' && !b?.may_exist);
        if (!refused) {
          // No answer, or one that cannot tell: the silence may exist, and
          // busy stays set.
          setMayExist(true);
          return;
        }
        busy.current = false;
        if (e.status === 409) {
          setConflict({ confirm_reasons: b?.confirm_reasons ?? [], unanswered_peers: b?.unanswered_peers ?? 0 });
        } else {
          setFailure(errorText(e, t));
        }
      },
    );
  };

  // Closed half done or not confirmed, there may be a silence for the caller to
  // show, and one it still shows may be replaced: extended again by its old id,
  // it would become two.
  const close = () => {
    onClose();
    if (half || mayExist) {
      onDone?.();
    }
  };

  return (
    // A create in flight keeps the dialog: its answer may say the silence may exist.
    <Modal
      className="silence"
      label={t(extend ? 'silence.extendTitle' : 'silence.title')}
      blocked={sending}
      onClose={close}
    >
      <h2>{t(extend ? 'silence.extendTitle' : 'silence.title')}</h2>
      {/* Until the presets load, the line by the buttons says why. */}
      {!loaded ? (
        p.error && (
          <button type="button" onClick={p.reload}>
            {t('poll.retry')}
          </button>
        )
      ) : (
        <>
          {missing && (
            <p className="notice banner">
              {t('silence.noPreset', { preset: t(`silence.preset.${preset}`, { name: alert?.deployment }) })}
            </p>
          )}
          {half && !sending && !mayExist && (
            <p className="notice banner">{t(extend ? 'silence.halfExtended' : 'silence.half')}</p>
          )}
          {extend && pods && <p>{t('silence.extendBoth', { name: deploymentOf(extend.matchers) })}</p>}
          {extend && <p className="text">{whereText(extend, t)}</p>}
          {!half && !!ps?.presets.length && (
            <fieldset>
              {ps.presets.map((x) => (
                <label key={x.kind}>
                  <input
                    type="radio"
                    name="preset"
                    checked={same(x.matchers, matchers)}
                    onChange={() => change(x.matchers, x.pod_matchers)}
                  />
                  {t(`silence.preset.${x.left_out ? 'similar' : x.kind}`, { name: deploymentOf(x.matchers) })}
                </label>
              ))}
            </fieldset>
          )}
          <Chips matchers={matchers ?? []} />
          {pods && <Chips matchers={pods} />}
          {/* The two silences of a deployment go as they are. */}
          {!extend && !pods && !half && (
            <details>
              <summary>{t('silence.edit')}</summary>
              <MatcherEditor matchers={matchers ?? []} onChange={change} />
            </details>
          )}
          <p className="line">
            <label>
              {t(extend ? 'silence.extend' : 'silence.duration')}{' '}
              <select value={dur} onChange={(e) => pick(e.target.value)}>
                {offered.map((d) => (
                  <option key={d} value={d}>
                    {extend ? t('silence.by', { time: formatDuration(goDuration(d)) }) : formatDuration(goDuration(d))}
                  </option>
                ))}
                <option value="until">{t('silence.untilOption')}</option>
              </select>
            </label>
            {dur === 'until' && (
              <label>
                {t('silence.until')}{' '}
                <input
                  type="datetime-local"
                  value={until}
                  min={localInput(new Date(earliest))}
                  max={localInput(new Date(now + max))}
                  onChange={(e) => setUntil(e.target.value)}
                />
              </label>
            )}
            {end && <span>{t('silence.ends', { time: formatTime(end.toISOString()) })}</span>}
          </p>
          <label className="comment">
            {t('silence.commentRequired')}
            <textarea
              value={comment}
              required
              placeholder={t('silence.commentHint')}
              onChange={(e) => setComment(e.target.value)}
            />
          </label>
          {valid && (
            <Preview
              ofAlert={!extend}
              data={preview?.data}
              error={preview?.error && errorText(preview.error, t)}
              confirm={{ confirm_reasons: reasons, unanswered_peers: confirm?.unanswered_peers ?? 0 }}
              leftOut={leftOutText(leftOut, t)}
              understood={understood}
              onUnderstood={(v) => setAgreed(v ? reasons : [])}
            />
          )}
        </>
      )}
      {failure && (
        <p role="alert" className="text" title={failure.title}>
          {failure.text}
        </p>
      )}
      {/* It is the reason the button is off: the button points at it. */}
      {mayExist && (
        <p id={blockedId} role="alert">
          {t(extend ? 'silence.mayExtend' : 'silence.mayExist')}{' '}
          {(pods || half) && `${t(extend ? `silence.extended.${half ? 'half' : 'none'}Unknown` : 'silence.two')} `}
          {/* On that very page it only closes the dialog, which has the list load again. */}
          <Link to="/silences" onClick={pathname === '/silences' ? close : undefined}>
            {t('nav.silences')}
          </Link>
        </p>
      )}
      {blocked && !mayExist && (
        // Presets that failed to load are an error to announce.
        <p id={blockedId} className="muted" role={p.error && !loaded ? 'alert' : undefined}>
          {blocked}
        </p>
      )}
      <p className="line">
        <button type="button" className="primary" disabled={!ready} aria-describedby={blocked && blockedId} onClick={submit}>
          {t(extend ? 'silence.extend' : 'silence.create')}
        </button>
        <button type="button" disabled={sending} aria-describedby={sending ? blockedId : undefined} onClick={close}>
          {t('dialog.cancel')}
        </button>
      </p>
    </Modal>
  );
}
