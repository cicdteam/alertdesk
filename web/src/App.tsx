// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { Component, startTransition, useState, type ReactNode } from 'react';
import { useTranslation } from 'react-i18next';
import { Link, NavLink, Outlet, Route, Routes, useLocation, useNavigate } from 'react-router';
import { ApiError, sendJSON } from './api/client';
import { LostClusters } from './components/LostClusters';
import { SkipLink } from './components/SkipLink';
import { setLanguage } from './i18n';
import { Card } from './pages/Card';
import { Dashboard } from './pages/Dashboard';
import { Feed } from './pages/Feed';
import { Login } from './pages/Login';
import { Resolve } from './pages/Resolve';
import { Rules } from './pages/Rules';
import { Silences } from './pages/Silences';
import { SessionGate, SessionProvider, useSession } from './session';

type Theme = 'light' | 'dark';

const themeKey = 'alertdesk.theme';

// setTheme applies theme and remembers the choice.
export function setTheme(theme: Theme): void {
  localStorage.setItem(themeKey, theme);
  document.documentElement.dataset.theme = theme;
}

// initTheme applies the stored theme, else dark: an on-call desk is often
// read at night.
export function initTheme(): void {
  const stored = localStorage.getItem(themeKey);
  document.documentElement.dataset.theme = stored === 'light' ? 'light' : 'dark';
}

// The header buttons name their action in aria-label: on a phone the theme
// button is an icon and the language button a code (styles.css).
function ThemeToggle() {
  const { t } = useTranslation();
  const [theme, setThemeState] = useState<Theme>(() =>
    document.documentElement.dataset.theme === 'dark' ? 'dark' : 'light',
  );
  const next = theme === 'dark' ? 'light' : 'dark';
  const label = t(next === 'dark' ? 'theme.toDark' : 'theme.toLight');
  return (
    <button
      type="button"
      aria-label={label}
      onClick={() => {
        setTheme(next);
        setThemeState(next);
      }}
    >
      <span className="wide-only">{label}</span>
      {/* A circle half filled: light and dark. */}
      <svg className="narrow-only" aria-hidden="true" width="16" height="16" viewBox="0 0 16 16">
        <circle cx="8" cy="8" r="6.5" fill="none" stroke="currentColor" strokeWidth="1.5" />
        <path d="M8 1.5a6.5 6.5 0 0 1 0 13z" fill="currentColor" />
      </svg>
    </button>
  );
}

// SourceLink is the GitHub mark linking to the project's source code.
function SourceLink() {
  const { t } = useTranslation();
  return (
    <a
      className="source"
      href="https://github.com/cicdteam/alertdesk"
      target="_blank"
      rel="noopener noreferrer"
      aria-label={t('source')}
    >
      {/* The GitHub mark (Octicons, MIT). */}
      <svg aria-hidden="true" width="18" height="18" viewBox="0 0 16 16">
        <path
          fill="currentColor"
          d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27.68 0 1.36.09 2 .27 1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0 0 16 8c0-4.42-3.58-8-8-8z"
        />
      </svg>
    </a>
  );
}

// Version is that of the server; a release links to its page.
function Version() {
  const { t } = useTranslation();
  const { version } = useSession().settings;
  if (!version) {
    return null;
  }
  const label = { className: 'version wide-only', title: t('version', { version }) };
  // Between releases git adds the number of commits and the last of them.
  const release = /^v?(\d+\.\d+\.\d+.*)$/.exec(version)?.[1];
  if (!release || /-g[0-9a-f]+$|-dirty$/.test(release)) {
    return <span {...label}>{version}</span>;
  }
  return (
    <a
      {...label}
      href={`https://github.com/cicdteam/alertdesk/releases/tag/v${release}`}
      target="_blank"
      rel="noopener noreferrer"
    >
      {version}
    </a>
  );
}

function LanguageToggle() {
  const { t, i18n } = useTranslation();
  const next = i18n.language === 'ru' ? 'en' : 'ru';
  return (
    <button type="button" lang={next} aria-label={t('lang.switch')} onClick={() => setLanguage(next)}>
      <span className="wide-only">{t('lang.switch')}</span>
      <span className="narrow-only">{next.toUpperCase()}</span>
    </button>
  );
}

// User shows who is signed in with the logout button, or a warning when
// there is no sign-in at all.
function User() {
  const { t } = useTranslation();
  const { me, signedOut } = useSession();
  const navigate = useNavigate();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  if (me.auth_mode === 'none') {
    return <span className="badge notice">{t('auth.disabled')}</span>;
  }
  const logout = () => {
    setBusy(true);
    return sendJSON('POST', '/api/v1/auth/logout').then(
      // One transition with the navigation: the gate of this page never sees
      // the dropped user, or it would send to /login?next=<this page>.
      () =>
        startTransition(() => {
          signedOut();
          void navigate('/login');
        }),
      (e: unknown) => {
        if (!(e instanceof ApiError)) {
          throw e;
        }
        setFailed(true);
        setBusy(false);
      },
    );
  };
  return (
    <>
      <span className="user">{me.name || me.login}</span>
      <button type="button" disabled={busy} onClick={() => void logout()}>
        {t('auth.logout')}
      </button>
      {failed && <span role="alert">{t('auth.logoutFailed')}</span>}
    </>
  );
}

function PageFailed() {
  const { t } = useTranslation();
  return (
    <>
      <p role="alert">{t('page.failed')}</p>
      <button type="button" onClick={() => location.reload()}>
        {t('page.reload')}
      </button>
    </>
  );
}

// PageBoundary shows PageFailed instead of a page that throws while it
// renders, so the navigation stays.
class PageBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    return this.state.failed ? <PageFailed /> : this.props.children;
  }
}

// Shell is the signed-in layout: navigation, user and the page.
function Shell() {
  const { t } = useTranslation();
  // Keyed by the path, so another page starts with a fresh boundary; a
  // filter change in the query keeps the page and what it holds.
  const { pathname } = useLocation();
  return (
    <>
      <SkipLink to="main">{t('nav.skip')}</SkipLink>
      <header>
        <nav>
          <NavLink to="/" end>
            {t('nav.dashboard')}
          </NavLink>
          <NavLink to="/alerts">{t('nav.alerts')}</NavLink>
          <NavLink to="/silences">{t('nav.silences')}</NavLink>
        </nav>
        <div className="controls">
          {/* The dashboard has a tile for each of them. */}
          {pathname !== '/' && <LostClusters />}
          <User />
          <SourceLink />
          <Version />
          <ThemeToggle />
          <LanguageToggle />
        </div>
      </header>
      <main id="main" tabIndex={-1}>
        <PageBoundary key={pathname}>
          <Outlet />
        </PageBoundary>
      </main>
    </>
  );
}

export function App() {
  const { t } = useTranslation();
  return (
    <SessionProvider>
      <Routes>
        <Route
          path="/login"
          element={
            <>
              <header>
                <SourceLink />
                <ThemeToggle />
                <LanguageToggle />
              </header>
              <main>
                <Login />
              </main>
            </>
          }
        />
        <Route
          element={
            <SessionGate>
              <Shell />
            </SessionGate>
          }
        >
          <Route path="/" element={<Dashboard />} />
          <Route path="/alerts" element={<Feed />} />
          <Route path="/a/:id" element={<Card />} />
          <Route path="/f/:source/:fingerprint" element={<Resolve />} />
          <Route path="/f/:source" element={<Resolve />} />
          <Route path="/rules" element={<Rules />} />
          <Route path="/silences" element={<Silences />} />
          <Route
            path="*"
            element={
              <>
                <h1>{t('notFound')}</h1>
                <p>
                  <Link to="/">{t('notFoundHome')}</Link>
                </p>
              </>
            }
          />
        </Route>
      </Routes>
    </SessionProvider>
  );
}
