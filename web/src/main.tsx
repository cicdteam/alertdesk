// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router';
import { App, initTheme } from './App';
import { initI18n } from './i18n';
import './fonts.css';
import './styles.css';

// The server's CSP blocks anything inline; make a violation visible.
document.addEventListener('securitypolicyviolation', (e) => {
  console.error('CSP violation', e.violatedDirective, e.blockedURI);
});

// A page that comes back starts empty or from memory, and only it knows when
// there is something to scroll (lib/useKept.ts).
history.scrollRestoration = 'manual';

initTheme();
void initI18n();

createRoot(document.getElementById('root') as HTMLElement).render(
  <StrictMode>
    <BrowserRouter>
      <App />
    </BrowserRouter>
  </StrictMode>,
);
