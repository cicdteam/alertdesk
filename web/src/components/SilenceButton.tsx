// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

// SilenceButton is the Silence of a row in a list: an icon, a crossed-out
// bell, that label names to screen readers and in its tooltip.
export function SilenceButton({ label, end, onClick }: { label: string; end?: boolean; onClick: () => void }) {
  return (
    <button type="button" className={end ? 'icon end' : 'icon'} aria-label={label} title={label} onClick={onClick}>
      <svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16">
        <path
          d="M3 11.5h10c-1-1-1.5-2-1.5-4.5a3.5 3.5 0 0 0-7 0c0 2.5-.5 3.5-1.5 4.5zM6.5 13.5h3M2 2l12 12"
          fill="none"
          stroke="currentColor"
          strokeWidth="1.5"
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      </svg>
    </button>
  );
}
