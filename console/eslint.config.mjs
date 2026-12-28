import js from '@eslint/js';
import svelte from 'eslint-plugin-svelte';
import globals from 'globals';
import tseslint from 'typescript-eslint';
import { consoleUxPlugin } from './scripts/eslint-ux-rules.mjs';

const tsFiles = ['**/*.{ts,tsx}'];
const scriptFiles = ['eslint.config.mjs', 'scripts/**/*.mjs', 'prettier.config.js'];
const svelteFiles = ['src/**/*.svelte', 'tests/**/*.svelte'];
const primitiveGuardedSvelteFiles = ['src/lib/features/**/*.svelte', 'src/lib/domain/**/*.svelte'];
const javaScriptRules = js.configs.recommended.rules;
const typeScriptRecommendedRules = tseslint.configs.recommended.reduce(
  (rules, config) => ({ ...rules, ...config.rules }),
  {}
);

function classTokens(text) {
  return String(text).trim().split(/\s+/).filter(Boolean);
}

function expressionHasClass(expr, target) {
  if (!expr) return false;
  if (expr.type === 'Literal' && typeof expr.value === 'string') {
    return classTokens(expr.value).includes(target);
  }
  if (expr.type === 'TemplateLiteral') {
    return (
      expr.quasis.some((quasi) => classTokens(quasi.value.cooked ?? quasi.value.raw).includes(target)) ||
      expr.expressions.some((item) => expressionHasClass(item, target))
    );
  }
  if (expr.type === 'ConditionalExpression') {
    return expressionHasClass(expr.consequent, target) || expressionHasClass(expr.alternate, target);
  }
  if (expr.type === 'LogicalExpression' || expr.type === 'BinaryExpression') {
    return expressionHasClass(expr.left, target) || expressionHasClass(expr.right, target);
  }
  if (expr.type === 'ArrayExpression') {
    return expr.elements.some((item) => expressionHasClass(item, target));
  }
  return false;
}

function hasClassName(node, target) {
  for (const attr of node.startTag?.attributes ?? []) {
    if (attr.type === 'SvelteDirective' && attr.kind === 'Class' && attr.key?.name?.name === target) {
      return true;
    }
    if (attr.type === 'SvelteAttribute' && attr.key?.name === 'class') {
      for (const part of attr.value ?? []) {
        if (part.type === 'SvelteLiteral' && classTokens(part.value).includes(target)) {
          return true;
        }
        if (part.type === 'SvelteMustacheTag' && expressionHasClass(part.expression, target)) {
          return true;
        }
      }
    }
  }
  return false;
}

function hasAttributeValue(node, attrName, target) {
  for (const attr of node.startTag?.attributes ?? []) {
    if (attr.type === 'SvelteAttribute' && attr.key?.name === attrName) {
      for (const part of attr.value ?? []) {
        if (part.type === 'SvelteLiteral' && part.value.trim() === target) {
          return true;
        }
        if (part.type === 'SvelteMustacheTag' && expressionHasClass(part.expression, target)) {
          return true;
        }
      }
    }
  }
  return false;
}

const rawInputTextTypes = new Set(['text', 'search', 'url', 'email', 'password', 'number', 'tel']);

function getInputType(node) {
  for (const attr of node.startTag?.attributes ?? []) {
    if (attr.type === 'SvelteAttribute' && attr.key?.name === 'type') {
      const parts = attr.value ?? [];
      if (parts.length === 1 && parts[0].type === 'SvelteLiteral') {
        return parts[0].value.trim().toLowerCase();
      }
      if (
        parts.length === 1 &&
        parts[0].type === 'SvelteMustacheTag' &&
        parts[0].expression?.type === 'Literal' &&
        typeof parts[0].expression.value === 'string'
      ) {
        return parts[0].expression.value.trim().toLowerCase();
      }
      return null;
    }
  }
  return '';
}

function isDirectFormFieldInput(node) {
  const parent = node.parent;
  if (!parent) return false;
  if (parent.type === 'SvelteElement' && parent.kind === 'component' && parent.name?.name === 'FormField') {
    return true;
  }
  if (
    parent.type === 'SvelteSnippetBlock' &&
    parent.parent?.type === 'SvelteElement' &&
    parent.parent.kind === 'component' &&
    parent.parent.name?.name === 'FormField'
  ) {
    return true;
  }
  return false;
}

function isInsideFormFieldLabel(node) {
  let current = node.parent;
  while (current) {
    if (
      current.type === 'SvelteElement' &&
      current.kind === 'html' &&
      current.name?.name === 'label' &&
      hasClassName(current, 'form-field')
    ) {
      return true;
    }
    current = current.parent;
  }
  return false;
}

const consolePrimitivesPlugin = {
  rules: {
    'no-raw-table': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && node.name?.name === 'table') {
              context.report({
                node,
                message: 'Use QueryTable (#lib/components/QueryTable.svelte) instead of raw <table>.'
              });
            }
          }
        };
      }
    },
    'no-raw-badge': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && hasClassName(node, 'badge')) {
              context.report({
                node,
                message: 'Use StatusBadge (#lib/components/StatusBadge.svelte) instead of hand-rolled .badge elements.'
              });
            }
          }
        };
      }
    },
    'no-raw-text-button': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && hasClassName(node, 'text-button')) {
              context.report({
                node,
                message: 'Use Button (#lib/components/Button.svelte) instead of bare .text-button controls.'
              });
            }
          }
        };
      }
    },
    'no-raw-textarea': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && node.name?.name === 'textarea') {
              context.report({
                node,
                message: 'Use TextareaField (#lib/components/TextareaField.svelte) instead of raw <textarea>.'
              });
            }
          }
        };
      }
    },
    'no-raw-select': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && node.name?.name === 'select') {
              context.report({
                node,
                message: 'Use SelectField (#lib/components/SelectField.svelte) instead of raw <select>.'
              });
            }
          }
        };
      }
    },
    'no-raw-switch': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && hasAttributeValue(node, 'role', 'switch')) {
              context.report({
                node,
                message: 'Use Switch (#lib/components/Switch.svelte) instead of raw role="switch" controls.'
              });
            }
          }
        };
      }
    },
    'no-raw-field-error': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && hasClassName(node, 'field-error')) {
              context.report({
                node,
                message:
                  'Use FieldError (#lib/components/FieldError.svelte) or FormField instead of raw .field-error elements.'
              });
            }
          }
        };
      }
    },
    'no-raw-input': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind !== 'html' || node.name?.name !== 'input') return;
            const inputType = getInputType(node);
            if (inputType === null) return;
            const isTextLike = inputType === '' || rawInputTextTypes.has(inputType);
            if (!isTextLike) return;
            if (inputType === 'search' || isDirectFormFieldInput(node) || isInsideFormFieldLabel(node)) {
              context.report({
                node,
                message: 'Use InputField (#lib/components/InputField.svelte) instead of raw <input>.'
              });
            }
          }
        };
      }
    },
    'no-raw-inline-problem': {
      meta: { type: 'problem', schema: [] },
      create(context) {
        return {
          SvelteElement(node) {
            if (node.kind === 'html' && hasClassName(node, 'inline-problem')) {
              context.report({
                node,
                message:
                  'Use FormErrorSummary (#lib/components/FormErrorSummary.svelte), QueryError (#lib/components/QueryError.svelte), or InlineQueryError (#lib/components/InlineQueryError.svelte) instead of raw .inline-problem elements.'
              });
            }
          }
        };
      }
    }
  }
};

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
      'console-ux/require-button-busy': 'error',
      'console-ux/require-repeated-button-context': 'error',
      'console-ux/no-generic-aria-label': 'error',
      'console-ux/no-bare-numeric-status-badge': 'error',
      'console-ux/no-dangling-aria-controls': 'error',
      'console-ux/require-unmount-focus-handoff': 'error',
      'console-ux/require-form-field-required': 'error',
      'console-ux/no-backend-jargon': 'error',
      'console-ux/require-filtered-table-status': 'error',
      'console-ux/no-direct-clipboard-write': 'error'
    }
  },
  {
    files: primitiveGuardedSvelteFiles,
    plugins: { primitives: consolePrimitivesPlugin },
    rules: {
      'primitives/no-raw-table': 'error',
      'primitives/no-raw-badge': 'error',
      'primitives/no-raw-text-button': 'error',
      'primitives/no-raw-textarea': 'error',
      'primitives/no-raw-select': 'error',
      'primitives/no-raw-switch': 'error',
      'primitives/no-raw-field-error': 'error',
      'primitives/no-raw-input': 'error',
      'primitives/no-raw-inline-problem': 'error',
      'console-ux/require-form-dialog': 'error',
      'console-ux/no-noninteractive-title': 'error'
    }
  }
];
