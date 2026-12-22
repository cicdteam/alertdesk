// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useEffect } from 'react';

const product = 'alertdesk';

// useTitle names the browser tab text, or the product alone while text is
// empty and once the page is gone: five open cards read apart.
export function useTitle(text: string | undefined): void {
  useEffect(() => {
    document.title = text || product;
    return () => {
      document.title = product;
    };
  }, [text]);
}
