import js from '@eslint/js';
import svelte from 'eslint-plugin-svelte';
import globals from 'globals';
import tseslint from 'typescript-eslint';
import { consoleUxPlugin } from './scripts/eslint-ux-rules.mjs';

const tsFiles = ['**/*.{ts,tsx}'];
const scriptFiles = ['eslint.config.mjs', 'scripts/**/*.mjs', 'prettier.config.js'];
const svelteFiles = ['src/**/*.svelte', 'tests/**/*.svelte'];
const javaScriptRules = js.configs.recommended.rules;
const typeScriptRecommendedRules = tseslint.configs.recommended.reduce(
  (rules, config) => ({ ...rules, ...config.rules }),
  {}
);

export default [
  {
    ignores: [
      '.svelte-kit/**',
      'build/**',
      'node_modules/**',
      'src/lib/management/schema.d.ts',
      'src/lib/management/requirements.ts',
      'src/lib/management/enums.ts'
    ]
  },
  ...svelte.configs['flat/recommended'],
  {
    files: scriptFiles,
    languageOptions: { sourceType: 'module', globals: globals.node },
    rules: { ...javaScriptRules, 'prefer-const': 'error' }
  },
  { files: tsFiles, rules: javaScriptRules },
  ...tseslint.configs.recommended.map((config) => ({ ...config, files: tsFiles })),
  {
    files: tsFiles,
    languageOptions: {
      parser: tseslint.parser,
      parserOptions: { sourceType: 'module' },
      globals: { ...globals.browser, ...globals.node }
    }
  },
  {
    files: svelteFiles,
    plugins: { '@typescript-eslint': tseslint.plugin, 'console-ux': consoleUxPlugin },
    languageOptions: { globals: globals.browser, parserOptions: { parser: tseslint.parser } },
    rules: {
      ...javaScriptRules,
      ...typeScriptRecommendedRules,
      // svelte/prefer-const replaces it so `$props()` and `$derived()` may stay `let`.
      'prefer-const': 'off',
      'svelte/prefer-const': 'error',
      'svelte/no-navigation-without-resolve': ['error', { ignoreLinks: true }],
      'console-ux/no-bare-empty-state': 'error',
      'console-ux/no-raw-loading-text': 'error',
      'console-ux/require-button-busy': 'error'
    }
  }
];
