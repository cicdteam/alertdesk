// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useCallback, useEffect, useRef, useState } from 'react';
import { ApiError, getJSON } from '../api/client';

export type Poll<T> = {
  data?: T;
  error?: ApiError;
  updatedAt?: Date;
  offline: boolean; // the last attempt got no answer
  reload: () => void;
};

// Path is what to fetch; a function builds it before each request, for a
// query that moves with time, and is the same path while it is the same
// function.
type Path = string | (() => string) | null;

type State<T> = { path: Path; data?: T; error?: ApiError; updatedAt?: Date };

// clientError tells an answer that will not change by asking again, as a
// 400 or 404 of alertdesk does; 401 (signed out), 408 and 429 may, and so may
// one that alertdesk did not send.
function clientError(e: ApiError): boolean {
  return e.ownStatus >= 400 && e.ownStatus < 500 && ![401, 408, 429].includes(e.ownStatus);
}

// usePoll fetches path at once and then every intervalMs, one request at a
// time, none while paused is set and only the first while the page is hidden
// (a tab opened in the background is named by it), and stops once until
// accepts an answer or after a client error. The last answer stays on
// errors. A null path fetches nothing; a new path or reload() starts over.
export function usePoll<T>(
  path: Path,
  opts: { intervalMs?: number; paused?: boolean; until?: (d: T) => boolean } = {},
): Poll<T> {
  const { intervalMs = 15_000, paused = false, until } = opts;
  const [state, setState] = useState<State<T>>({ path });
  const [reloads, setReloads] = useState(0);
  const untilRef = useRef(until);
  useEffect(() => {
    untilRef.current = until;
  });

  useEffect(() => {
    if (path === null || paused) {
      return;
    }
    const ctl = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let missed = false; // a tick came while hidden
    const next = () => {
      timer = setTimeout(tick, intervalMs);
    };
    const tick = () => {
      missed = document.hidden;
      if (!missed) {
        run();
      }
    };
    const run = () => {
      getJSON<T>(typeof path === 'function' ? path() : path, ctl.signal).then(
        (data) => {
          if (ctl.signal.aborted) {
            return;
          }
          setState({ path, data, updatedAt: new Date() });
          if (!untilRef.current?.(data)) {
            next();
          }
        },
        (e: unknown) => {
          if (ctl.signal.aborted) {
            return;
          }
          if (!(e instanceof ApiError)) {
            throw e;
          }
          setState((s) => (s.path === path ? { ...s, error: e } : { path, error: e }));
          if (!clientError(e)) {
            next();
          }
        },
      );
    };
    const onVisible = () => {
      if (missed) {
        tick();
      }
    };
    document.addEventListener('visibilitychange', onVisible);
    run();
    return () => {
      ctl.abort();
      clearTimeout(timer);
      document.removeEventListener('visibilitychange', onVisible);
    };
  }, [path, paused, intervalMs, reloads]);
  const reload = useCallback(() => setReloads((n) => n + 1), []);

  // An answer for another path is not this path's.
  const cur = state.path === path ? state : undefined;
  return {
    data: cur?.data,
    error: cur?.error,
    updatedAt: cur?.updatedAt,
    offline: cur?.error?.status === 0,
    reload,
  };
}
