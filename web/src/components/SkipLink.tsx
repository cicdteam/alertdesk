// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import type { ReactNode } from 'react';

// SkipLink moves the keyboard past what stands before the element with the id
// to, which takes the focus (tabIndex -1). It shows only while it has the
// focus itself. It is no jump by hash: the address is the page's.
export function SkipLink({ to, children }: { to: string; children: ReactNode }) {
  return (
    <a
      className="skip"
      href={`#${to}`}
      onClick={(e) => {
        e.preventDefault();
        document.getElementById(to)?.focus();
      }}
    >
      {children}
    </a>
  );
}
