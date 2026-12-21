// SPDX-License-Identifier: Apache-2.0
// Copyright 2026 Andrei Taranik

import js from '@eslint/js';
import reactHooks from 'eslint-plugin-react-hooks';
import { defineConfig, globalIgnores } from 'eslint/config';
import tseslint from 'typescript-eslint';

export default defineConfig([
  globalIgnores(['dist']),
  js.configs.recommended,
  tseslint.configs.strict,
  { files: ['src/**'], ...reactHooks.configs.flat.recommended },
  {
    rules: {
      'no-restricted-syntax': [
        'error',
        {
          selector: "JSXAttribute[name.name='dangerouslySetInnerHTML']",
          message: 'render untrusted text as text',
        },
      ],
    },
  },
]);
