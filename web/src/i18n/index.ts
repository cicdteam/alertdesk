// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import i18n from 'i18next';
import { initReactI18next } from 'react-i18next';
import en from './en.json';
import ru from './ru.json';

const storageKey = 'alertdesk.lang';

// detect returns the stored choice, else the first browser language
// alertdesk speaks, else en.
function detect(): 'en' | 'ru' {
  const stored = localStorage.getItem(storageKey);
  if (stored === 'en' || stored === 'ru') {
    return stored;
  }
  const lang = navigator.languages.find((l) => l.startsWith('ru') || l.startsWith('en'));
  return lang?.startsWith('ru') ? 'ru' : 'en';
}

// initI18n starts i18next in lang, or in the detected language when lang is
// not given. Called again, it only switches the language.
export async function initI18n(lang?: string): Promise<void> {
  const lng = lang ?? detect();
  if (i18n.isInitialized) {
    await i18n.changeLanguage(lng);
    return;
  }
  i18n.on('languageChanged', (l) => {
    document.documentElement.lang = l;
  });
  await i18n.use(initReactI18next).init({
    resources: { en: { translation: en }, ru: { translation: ru } },
    lng,
    fallbackLng: 'en',
    interpolation: { escapeValue: false }, // React escapes text itself
  });
}

// allKey is the key of a link to "all N" things: key, or key + 'One' for
// exactly one. The plural form one of i18next is no help: in Russian it holds
// 21 and 31 too, which read "все 21".
export function allKey(key: string, count: number): string {
  return count === 1 ? `${key}One` : key;
}

// setLanguage switches the language and remembers the choice.
export function setLanguage(lang: 'en' | 'ru'): void {
  localStorage.setItem(storageKey, lang);
  void i18n.changeLanguage(lang);
}
