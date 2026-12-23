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

initTheme();
void initI18n();

createRoot(document.getElementById('root') as HTMLElement).render(
  <StrictMode>
    <BrowserRouter>
      <App />
    </BrowserRouter>
  </StrictMode>,
);
