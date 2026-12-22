// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { copy } from '../lib/share';

// CopyButton copies the text make gives at the click and says so; without
// a clipboard it shows the text to copy by hand. label and what are the i18n
// keys of the button and of that text.
export function CopyButton({
  className,
  make,
  label,
  what,
}: {
  className?: string;
  make: () => string;
  label: string;
  what: string;
}) {
  const { t } = useTranslation();
  const [shared, setShared] = useState<{ text: string; copied: boolean }>();
  const share = () => {
    const text = make();
    void copy(text).then((copied) => setShared({ text, copied }));
  };
  return (
    <>
      <button type="button" className={className} onClick={share}>
        {t(label)}
      </button>
      {shared && ' '}
      {shared &&
        (shared.copied ? (
          <span role="status">{t('feed.copied')}</span>
        ) : (
          <input readOnly aria-label={t(what)} value={shared.text} onFocus={(e) => e.target.select()} />
        ))}
    </>
  );
}

// ShareButton copies the text for a chat that make gives.
export function ShareButton({ make }: { make: () => string }) {
  return <CopyButton make={make} label="feed.share" what="feed.shareText" />;
}

// CopyLink copies the link alone that make gives.
export function CopyLink({ make }: { make: () => string }) {
  return <CopyButton make={make} label="feed.link" what="feed.linkText" />;
}
