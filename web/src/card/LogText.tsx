// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useLayoutEffect, useRef } from 'react';

// LogText is a log in its box, scrolled to its end, where the reason it
// stopped usually is; a new text scrolls there again.
export function LogText({ text }: { text: string }) {
  const ref = useRef<HTMLPreElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (el) {
      el.scrollTop = el.scrollHeight;
    }
  }, [text]);
  return (
    <pre ref={ref} className="log">
      {text}
    </pre>
  );
}
