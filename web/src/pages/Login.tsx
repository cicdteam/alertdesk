// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useRef, useState, type FormEvent } from 'react';
import { useTranslation } from 'react-i18next';
import { Navigate, useNavigate, useSearchParams } from 'react-router';
import { ApiError, getJSON, sendJSON } from '../api/client';
import { safeNext } from '../lib/links';
import { useSessionState } from '../session';

export function Login() {
  const { t } = useTranslation();
  const { me, error: sessionError, reload } = useSessionState();
  const [params] = useSearchParams();
  const navigate = useNavigate();
  const [login, setLogin] = useState('');
  const [password, setPassword] = useState('');
  const [error, setError] = useState('');
  const [busy, setBusy] = useState(false);
  const passwordRef = useRef<HTMLInputElement>(null);

  if (me?.auth_mode === 'none') {
    return <Navigate to="/" replace />;
  }
  // Until the session is known the page may still have to go home.
  if (!me && !sessionError) {
    return null;
  }

  const message = (e: ApiError): string => {
    switch (e.code) {
      case 'invalid_credentials':
        return t('login.invalidCredentials');
      case 'not_in_group':
        return t('login.notInGroup');
      case 'too_many_attempts':
        return t('login.tooManyAttempts', { count: Math.ceil((e.retryAfter ?? 60) / 60) });
      case 'ldap_unavailable':
        return t('login.ldapUnavailable');
      case 'cookie_refused':
        return t('login.cookieRefused');
      default:
        return t('login.failed');
    }
  };

  const submit = async (ev: FormEvent) => {
    ev.preventDefault();
    setBusy(true);
    try {
      await sendJSON('POST', '/api/v1/auth/login', { login, password });
      // A 401 right after a good login is a cookie the browser did not keep.
      await getJSON('/api/v1/auth/me').catch((e: unknown) => {
        throw e instanceof ApiError && e.status === 401 ? new ApiError(401, 'cookie_refused') : e;
      });
      await reload();
      navigate(safeNext(params.get('next')), { replace: true });
    } catch (e) {
      if (!(e instanceof ApiError)) {
        throw e;
      }
      setError(message(e));
      if (e.code === 'invalid_credentials') {
        setPassword('');
        passwordRef.current?.focus();
      }
      setBusy(false);
    }
  };

  return (
    <form className="login" onSubmit={(ev) => void submit(ev)}>
      <div className="brand">
        <h1>alertdesk</h1>
        <p>{t('login.tagline')}</p>
      </div>
      <h2>{t('login.title')}</h2>
      <label>
        {t('login.login')}
        <input
          name="login"
          autoComplete="username"
          required
          value={login}
          onChange={(ev) => setLogin(ev.target.value)}
        />
      </label>
      <label>
        {t('login.password')}
        <input
          ref={passwordRef}
          name="password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={(ev) => setPassword(ev.target.value)}
        />
      </label>
      {error && <p role="alert">{error}</p>}
      <button type="submit" className="primary" disabled={busy}>
        {t('login.submit')}
      </button>
    </form>
  );
}
