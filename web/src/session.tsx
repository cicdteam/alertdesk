// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Navigate, useLocation, useNavigate } from 'react-router';
import { ApiError, getJSON, onUnauthorized } from './api/client';
import type { Me, Settings } from './api/types';
import { forgetKept } from './lib/useKept';

type State = { me?: Me; settings?: Settings; error?: ApiError };
type Session = State & { reload: () => Promise<void>; signedOut: () => void };

const SessionContext = createContext<Session>({ reload: () => Promise.resolve(), signedOut: () => undefined });

// loginPath is where a 401 at location l sends the user.
function loginPath(l: { pathname: string; search: string }): string {
  return `/login?next=${encodeURIComponent(l.pathname + l.search)}`;
}

// SessionProvider loads the user and the settings once (again on reload) and
// sends the user to /login on any 401, unless already there.
export function SessionProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<State>({});
  const navigate = useNavigate();
  const location = useLocation();

  const reload = useCallback(
    () =>
      Promise.all([getJSON<Me>('/api/v1/auth/me'), getJSON<Settings>('/api/v1/settings')]).then(
        ([me, settings]) => setState({ me, settings }),
        (e: unknown) => {
          if (!(e instanceof ApiError)) {
            throw e;
          }
          setState((s) => ({ ...s, error: e }));
        },
      ),
    [],
  );
  useEffect(() => {
    void reload();
  }, [reload]);
  // After a logout the session is what a 401 would make it: no user, and
  // the gate sends any page to /login.
  const signedOut = useCallback(
    () => setState((s) => ({ settings: s.settings, error: new ApiError(401, 'unauthenticated') })),
    [],
  );

  const onLogin = location.pathname === '/login';
  const to = loginPath(location);
  // A logout and a 401 both lead to /login, and another user may sign in.
  useEffect(() => {
    if (onLogin) {
      forgetKept();
    }
  }, [onLogin]);
  useEffect(() => {
    if (!onLogin) {
      return onUnauthorized(() => navigate(to, { replace: true }));
    }
  }, [onLogin, to, navigate]);

  const value = useMemo(() => ({ ...state, reload, signedOut }), [state, reload, signedOut]);
  return <SessionContext.Provider value={value}>{children}</SessionContext.Provider>;
}

// useSessionState is the session as loaded so far, for pages outside the gate.
export function useSessionState(): Session {
  return useContext(SessionContext);
}

// useSession is the signed-in session; only for pages under SessionGate.
export function useSession(): { me: Me; settings: Settings; signedOut: () => void } {
  const { me, settings, signedOut } = useContext(SessionContext);
  if (!me || !settings) {
    throw new Error('useSession outside SessionGate');
  }
  return { me, settings, signedOut };
}

// SessionGate renders children once the session is loaded: nothing while it
// loads, /login on 401, and a retry when it could not be loaded.
export function SessionGate({ children }: { children: ReactNode }) {
  const { t } = useTranslation();
  const { me, settings, error, reload } = useContext(SessionContext);
  const location = useLocation();
  if (me && settings) {
    return children;
  }
  if (error?.status === 401) {
    return <Navigate to={loginPath(location)} replace />;
  }
  if (!error) {
    return null;
  }
  return (
    <main>
      <p role="alert">{t('session.failed')}</p>
      <button type="button" onClick={() => void reload()}>
        {t('session.retry')}
      </button>
    </main>
  );
}
