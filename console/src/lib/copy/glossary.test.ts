import { readdirSync, readFileSync } from 'node:fs';
import { dirname, relative, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { BANNED_COPY_TERMS, FIELDS, SECRETS, SECTION_COPY, SECTIONS } from '#lib/copy/glossary.js';
import { MANAGEMENT_RULES } from '#lib/management/requirements.js';
import type { Grant } from '#lib/session/authorization.js';
import { paletteEntries } from '#lib/shell/navigation.js';
import { NAVIGATION_SECTIONS, SETTINGS } from '#lib/shell/navigationTree.js';

const LIB_DIR = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const FEATURES_DIR = resolve(LIB_DIR, 'features');

const ESLINT_CONFIG_URL = new URL('../../../eslint.config.mjs', import.meta.url).href;
const CONSOLE_README_PATH = fileURLToPath(new URL('../../../README.md', import.meta.url));
const CONSOLE_DOCS_PATH = fileURLToPath(new URL('../../../../docs/use/console.md', import.meta.url));

type FlatConfigEntry = { readonly files?: readonly string[]; readonly rules?: Readonly<Record<string, unknown>> };

function isRuleEnabled(setting: unknown): boolean {
  const severity = Array.isArray(setting) ? setting[0] : setting;
  return severity !== undefined && severity !== 'off' && severity !== 0;
}

const FULL_GRANT: Grant = {
  operations: [
    ...new Set(
      Object.values(MANAGEMENT_RULES).flatMap((rule) =>
        rule.alternatives.flatMap((alternative) => alternative.operations)
      )
    )
  ],
  access_scope: 'global'
};

function collectStrings(value: unknown, prefix = ''): Array<{ path: string; text: string }> {
  if (typeof value === 'string') return [{ path: prefix, text: value }];
  if (value && typeof value === 'object') {
    return Object.entries(value).flatMap(([key, entry]) => collectStrings(entry, prefix ? `${prefix}.${key}` : key));
  }
  return [];
}

function escapeRegExp(value: string): string {
  return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function bannedTermPattern(term: string): RegExp {
  return new RegExp(`(?<![a-z0-9_])${escapeRegExp(term)}(?![a-z0-9_])`, 'i');
}

function isTechnicalLiteral(text: string): boolean {
  const trimmed = text.trim();
  if (!trimmed) return true;
  return (
    trimmed.startsWith('/api/') ||
    trimmed.startsWith('#lib/') ||
    trimmed.startsWith('$app/') ||
    trimmed.startsWith('./') ||
    trimmed.startsWith('../')
  );
}

function extractScriptStrings(source: string): string[] {
  const withoutImports = source.replace(/^\s*(?:import|export)\s+[^;\n]*from\s+['"][^'"]+['"];?/gm, '');
  const results: string[] = [];
  const tokenPattern = /\/\*[\s\S]*?\*\/|\/\/[^\n]*|'(?:\\.|[^'\\\n])*'|"(?:\\.|[^"\\\n])*"|`(?:\\.|[^`\\])*`/g;

  for (const match of withoutImports.matchAll(tokenPattern)) {
    const token = match[0];
    if (token.startsWith('//') || token.startsWith('/*')) continue;
    const inner = token.slice(1, -1);
    if (token.startsWith('`')) {
      // Only inspect literal text segments of template literals, not ${...} expressions.
      const literalParts = inner.replace(/\$\{[^}]*\}/g, ' ');
      if (!isTechnicalLiteral(literalParts)) results.push(literalParts);
    } else if (!isTechnicalLiteral(inner)) {
      results.push(inner);
    }
  }
  return results;
}

export function extractUserVisibleCopy(source: string, isSvelte: boolean): string[] {
  if (!isSvelte) return extractScriptStrings(source);

  const snippets: string[] = [];
  const scriptPattern = /<script\b[^>]*>([\s\S]*?)<\/script>/gi;
  for (const match of source.matchAll(scriptPattern)) {
    snippets.push(...extractScriptStrings(match[1]));
  }

  let markup = source
    .replace(scriptPattern, '')
    .replace(/<style\b[^>]*>[\s\S]*?<\/style>/gi, '')
    .replace(/<!--[\s\S]*?-->/g, '');

  // Extract string literals inside Svelte { ... } expressions without matching identifiers.
  const expressionStrings = markup.match(/\{[^{}]*\}/g) ?? [];
  for (const expr of expressionStrings) {
    snippets.push(...extractScriptStrings(expr));
  }

  // Extract quoted attribute values for copy-bearing HTML/component attributes.
  const attrPattern =
    /\b(?:label|title|caption|emptyTitle|emptyText|loading|placeholder|hint|description|aria-label|errorTitle|failure|submit|confirmLabel|body)="([^"]*)"/g;
  for (const match of markup.matchAll(attrPattern)) {
    if (!isTechnicalLiteral(match[1])) snippets.push(match[1]);
  }

  // Remove tags and Svelte expressions to inspect plain rendered text nodes.
  markup = markup.replace(/\{[^{}]*\}/g, ' ').replace(/<[^>]+>/g, '\n');
  for (const line of markup.split('\n')) {
    const trimmed = line.replace(/\s+/g, ' ').trim();
    if (trimmed) snippets.push(trimmed);
  }

  return snippets;
}

function listFeatureSourceFiles(dir: string): string[] {
  const files: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const full = resolve(dir, entry.name);
    if (entry.isDirectory()) {
      if (entry.name === 'test' || entry.name === '__tests__') continue;
      files.push(...listFeatureSourceFiles(full));
    } else if (
      (entry.name.endsWith('.svelte') || entry.name.endsWith('.ts')) &&
      !entry.name.endsWith('.test.ts') &&
      !entry.name.endsWith('.d.ts')
    ) {
      files.push(full);
    }
  }
  return files;
}

describe('copy glossary', () => {
  it('aligns canonical section labels with sidebar navigation tabs', () => {
    const tabLabels = new Map(
      [...NAVIGATION_SECTIONS.flatMap((section) => section.items), SETTINGS]
        .flatMap((item) => item.tabs ?? [])
        .map((leaf) => [leaf.href, leaf.label])
    );

    expect(tabLabels.get('/activity/tasks')).toBe(SECTIONS.agentToAgentTasks);
    expect(tabLabels.get('/budgets/exposure')).toBe(SECTIONS.pendingAgentSpend);
    expect(tabLabels.get('/exports/telemetry')).toBe(SECTIONS.telemetryExports);
    expect(tabLabels.get('/exports/signed')).toBe(SECTIONS.signedUsageRecords);
    expect(tabLabels.get('/usage/routing')).toBe(SECTIONS.routingSavings);
    expect(tabLabels.get('/settings/configuration')).toBe(SECTIONS.configurationImportExport);
  });

  it('contains no empty strings or banned internal backend terms', () => {
    const entries = [
      ...collectStrings(SECTIONS, 'SECTIONS'),
      ...collectStrings(SECTION_COPY, 'SECTION_COPY'),
      ...collectStrings(SECRETS, 'SECRETS'),
      ...collectStrings(FIELDS, 'FIELDS')
    ];

    expect(entries.length).toBeGreaterThan(0);

    for (const { path, text } of entries) {
      expect(text.trim(), `${path} should not be empty`).not.toBe('');
      for (const banned of BANNED_COPY_TERMS) {
        expect(bannedTermPattern(banned).test(text), `${path} should not contain banned term "${banned}"`).toBe(false);
      }
    }
  });

  it('keeps field labels under 40 characters and hints to one short sentence', () => {
    for (const [key, field] of Object.entries(FIELDS)) {
      expect(field.label.length, `FIELDS.${key}.label exceeds 40 characters`).toBeLessThan(40);
      expect(field.hint, `FIELDS.${key}.hint should be a single line`).not.toContain('\n');
      expect(field.hint.endsWith('.'), `FIELDS.${key}.hint should end with a period`).toBe(true);
    }
  });

  it('keeps console/README.md free of banned copy terms', () => {
    const readme = readFileSync(CONSOLE_README_PATH, 'utf8').toLowerCase();
    for (const banned of BANNED_COPY_TERMS) {
      expect(readme, `console/README.md should not contain banned term "${banned}"`).not.toContain(banned);
    }
  });

  it('keeps console/README.md synced with enabled primitives/* and console-ux/* ESLint rules and scopes', async () => {
    const mod = (await import(ESLINT_CONFIG_URL)) as { default: readonly FlatConfigEntry[] };
    const ruleStates = new Map<string, boolean>();
    const scopedRules: Array<{ files: readonly string[]; rules: string[] }> = [];

    for (const entry of mod.default) {
      const entryRules: string[] = [];
      for (const [ruleId, setting] of Object.entries(entry.rules ?? {})) {
        if (ruleId.startsWith('primitives/') || ruleId.startsWith('console-ux/')) {
          const enabled = isRuleEnabled(setting);
          ruleStates.set(ruleId, enabled);
          if (enabled) entryRules.push(ruleId);
        }
      }
      if (entryRules.length > 0 && entry.files?.length) {
        scopedRules.push({ files: entry.files, rules: entryRules });
      }
    }

    const enabledRules = [...ruleStates.entries()].filter(([, enabled]) => enabled).map(([ruleId]) => ruleId);
    expect(enabledRules.length).toBeGreaterThan(0);

    const readme = readFileSync(CONSOLE_README_PATH, 'utf8');
    for (const ruleId of enabledRules) {
      expect(readme, `console/README.md should document ESLint rule "${ruleId}"`).toContain(ruleId);
    }

    const boundariesStart = readme.indexOf('## Boundaries');
    const sharedLayersStart = readme.indexOf('### Shared layers', boundariesStart);
    expect(boundariesStart).toBeGreaterThan(-1);
    expect(sharedLayersStart).toBeGreaterThan(boundariesStart);

    const boundariesSection = readme.slice(boundariesStart, sharedLayersStart);
    const scopeBullets = boundariesSection.split(/\n(?=- )/).filter((block) => block.startsWith('- '));
    const broadSvelteBullet = scopeBullets.find((bullet) => bullet.includes('`src/**/*.svelte`'));
    const primitiveGuardedBullet = scopeBullets.find((bullet) => bullet.includes('`src/lib/features/**/*.svelte`'));

    expect(broadSvelteBullet, 'console/README.md Boundaries should have a broad Svelte files bullet').toBeDefined();
    expect(
      primitiveGuardedBullet,
      'console/README.md Boundaries should have a feature/domain Svelte files bullet'
    ).toBeDefined();

    const broadEntry = scopedRules.find((entry) => entry.files.includes('src/**/*.svelte'));
    const primitiveGuardedEntry = scopedRules.find((entry) => entry.files.includes('src/lib/features/**/*.svelte'));
    expect(broadEntry).toBeDefined();
    expect(primitiveGuardedEntry).toBeDefined();

    for (const glob of broadEntry!.files) {
      expect(broadSvelteBullet, `console/README.md should document broad Svelte glob "${glob}"`).toContain(glob);
    }
    for (const glob of primitiveGuardedEntry!.files) {
      expect(
        primitiveGuardedBullet,
        `console/README.md should document primitiveGuardedSvelteFiles glob "${glob}"`
      ).toContain(glob);
    }
    expect(primitiveGuardedEntry!.files).toContain('src/lib/domain/**/*.svelte');

    for (const ruleId of broadEntry!.rules) {
      expect(broadSvelteBullet, `broad Svelte bullet should document "${ruleId}"`).toContain(ruleId);
      expect(primitiveGuardedBullet, `feature/domain bullet should not misplace "${ruleId}"`).not.toContain(ruleId);
    }
    for (const ruleId of primitiveGuardedEntry!.rules) {
      expect(primitiveGuardedBullet, `feature/domain bullet should document "${ruleId}"`).toContain(ruleId);
      expect(broadSvelteBullet, `broad Svelte bullet should not misplace "${ruleId}"`).not.toContain(ruleId);
    }
  });

  it('keeps console/README.md synced with every console/src/lib/features/ directory', () => {
    const featureDirs = readdirSync(FEATURES_DIR, { withFileTypes: true })
      .filter((entry) => entry.isDirectory())
      .map((entry) => entry.name)
      .sort();

    expect(featureDirs.length).toBeGreaterThan(0);

    const readme = readFileSync(CONSOLE_README_PATH, 'utf8');
    const ownershipStart = readme.indexOf('## Feature ownership');
    const boundariesStart = readme.indexOf('## Boundaries', ownershipStart);
    expect(ownershipStart).toBeGreaterThan(-1);
    expect(boundariesStart).toBeGreaterThan(ownershipStart);

    const ownershipSection = readme.slice(ownershipStart, boundariesStart);
    for (const dir of featureDirs) {
      expect(ownershipSection, `console/README.md Feature ownership should document "${dir}"`).toContain(`\`${dir}\``);
    }
  });

  it('keeps console/README.md synced with every shared console/src/lib/ directory and key UI primitives', () => {
    const sharedDirs = readdirSync(LIB_DIR, { withFileTypes: true })
      .filter((entry) => entry.isDirectory() && entry.name !== 'features')
      .map((entry) => entry.name)
      .sort();

    expect(sharedDirs.length).toBeGreaterThan(0);

    const readme = readFileSync(CONSOLE_README_PATH, 'utf8');
    for (const dir of sharedDirs) {
      expect(readme, `console/README.md should document shared layer "${dir}/"`).toContain(`${dir}/`);
    }

    for (const reference of [
      '/batch-jobs',
      '/batch-jobs/[jobId]',
      '/traces/[traceId]',
      'handoffFocusOnUnmount',
      'FormRequiredLegend',
      'hasControl',
      'unitLabel',
      'externalErrorId',
      'srContext',
      'FilterStatus',
      'InfoPopover',
      'TruncatedValue',
      'CodeBlock',
      'WaterfallTimeline'
    ]) {
      expect(readme, `console/README.md should document "${reference}"`).toContain(reference);
    }
  });

  it('keeps docs/use/console.md synced with every sidebar section label and key Playground terms', () => {
    const consoleDocs = readFileSync(CONSOLE_DOCS_PATH, 'utf8');
    for (const section of NAVIGATION_SECTIONS) {
      expect(consoleDocs, `docs/use/console.md should document section "${section.label}"`).toContain(section.label);
    }
    for (const term of ['Compare', 'Export code', 'Raw frames', 'Conversation thread', 'TTFT', 'estimated_cost']) {
      expect(consoleDocs, `docs/use/console.md should document Playground term "${term}"`).toContain(term);
    }
  });

  it('keeps docs/use/console.md synced with the LiteLLM import route shortcut', () => {
    const litellmShortcut = paletteEntries(FULL_GRANT).find((entry) => entry.href.includes('format=litellm'));
    expect(litellmShortcut, 'navigation.ts should register a LiteLLM import shortcut').toBeDefined();

    const consoleDocs = readFileSync(CONSOLE_DOCS_PATH, 'utf8');
    expect(consoleDocs, `docs/use/console.md should document LiteLLM shortcut "${litellmShortcut!.href}"`).toContain(
      litellmShortcut!.href
    );
  });

  it('keeps banned internal terms out of user-visible copy across console feature views', () => {
    const files = listFeatureSourceFiles(FEATURES_DIR);
    expect(files.length).toBeGreaterThan(0);

    const violations: string[] = [];
    for (const file of files) {
      const source = readFileSync(file, 'utf8');
      const snippets = extractUserVisibleCopy(source, file.endsWith('.svelte'));
      for (const snippet of snippets) {
        for (const banned of BANNED_COPY_TERMS) {
          if (bannedTermPattern(banned).test(snippet)) {
            violations.push(`${relative(FEATURES_DIR, file)}: found "${banned}" in "${snippet}"`);
          }
        }
      }
    }

    expect(violations).toEqual([]);
  });

  it('detects banned user-visible copy while ignoring API properties and TypeScript identifiers', () => {
    const cleanSample = `
      <script lang="ts">
        // gateway epochs comment should be ignored
        const payload = { allow_unsealed_vectors: true, process_epoch: 'ep-1', gateway_epochs: 2 };
      </script>
      <code>{payload.process_epoch}</code>
    `;
    const cleanSnippets = extractUserVisibleCopy(cleanSample, true);
    for (const snippet of cleanSnippets) {
      for (const banned of BANNED_COPY_TERMS) {
        expect(bannedTermPattern(banned).test(snippet)).toBe(false);
      }
    }

    const dirtySample = `
      <script lang="ts">
        const title = 'Unclean gateway epochs';
      </script>
      <section aria-label="Upload artifact">
        <h2>Configuration promotion</h2>
      </section>
    `;
    const dirtySnippets = extractUserVisibleCopy(dirtySample, true);
    const matched = BANNED_COPY_TERMS.filter((banned) =>
      dirtySnippets.some((snippet) => bannedTermPattern(banned).test(snippet))
    );
    expect(matched).toEqual(expect.arrayContaining(['gateway epochs', 'upload artifact', 'configuration promotion']));
  });

  it('keeps raw identifier prompts out of FormField labels and EntityPicker emptyLabel props', () => {
    const files = listFeatureSourceFiles(FEATURES_DIR).filter((file) => file.endsWith('.svelte'));
    expect(files.length).toBeGreaterThan(0);

    const violations: string[] = [];
    for (const file of files) {
      const source = readFileSync(file, 'utf8');
      for (const issue of findRawIdentifierPickerPrompts(source)) {
        violations.push(`${relative(FEATURES_DIR, file)}: ${issue}`);
      }
    }

    expect(violations).toEqual([]);
  });

  it('rejects FormField blocks wrapping EntityPicker with raw identifier prompts', () => {
    const badSample = `
      <FormField label="Owning project UUID">
        {#snippet control(attributes)}
          <EntityPicker {...attributes} source={projectOptions} emptyLabel="Choose or paste a revision UUID" />
        {/snippet}
      </FormField>
      <FormField label="API-key grants (one per line)">
        {#snippet control(attributes)}
          <EntityPicker {...attributes} source={apiKeyOptions} emptyLabel="IDs separated by commas" />
        {/snippet}
      </FormField>
    `;
    const issues = findRawIdentifierPickerPrompts(badSample);
    expect(issues.length).toBeGreaterThanOrEqual(4);
    expect(issues.some((issue) => issue.includes('Owning project UUID'))).toBe(true);
    expect(issues.some((issue) => issue.includes('Choose or paste a revision UUID'))).toBe(true);
    expect(issues.some((issue) => issue.includes('one per line'))).toBe(true);
    expect(issues.some((issue) => issue.includes('separated by commas'))).toBe(true);

    const cleanSample = `
      <InputField label="Target ID" />
      <FormField label="Owning project">
        {#snippet control(attributes)}
          <EntityPicker {...attributes} source={projectOptions} emptyLabel="Choose a project" />
        {/snippet}
      </FormField>
    `;
    expect(findRawIdentifierPickerPrompts(cleanSample)).toEqual([]);
  });
});

const RAW_PICKER_PROMPT_PATTERN = /\b(?:UUIDs?|IDs?)\b|one per line|separated by commas/i;

function resolveFieldLabelExpression(expr: string): string[] {
  const fieldRef = expr.match(/\bFIELDS\.([A-Za-z0-9_]+)\.label\b/);
  if (fieldRef) {
    const entry = FIELDS[fieldRef[1] as keyof typeof FIELDS];
    if (entry) return [entry.label];
  }
  return extractScriptStrings(expr);
}

function extractAttributeValues(tag: string, attrName: string): string[] {
  const values: string[] = [];
  const quoted = new RegExp(`\\b${attrName}="([^"]*)"`, 'g');
  for (const match of tag.matchAll(quoted)) {
    values.push(match[1]);
  }
  const braced = new RegExp(`\\b${attrName}=\\{([\\s\\S]*?)\\}`, 'g');
  for (const match of tag.matchAll(braced)) {
    values.push(...resolveFieldLabelExpression(match[1]));
  }
  return values;
}

export function findRawIdentifierPickerPrompts(source: string): string[] {
  const markup = source
    .replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, '')
    .replace(/<style\b[^>]*>[\s\S]*?<\/style>/gi, '')
    .replace(/<!--[\s\S]*?-->/g, '');

  const issues: string[] = [];
  const formFieldPattern = /<FormField\b([\s\S]*?)<\/FormField>/g;
  for (const block of markup.matchAll(formFieldPattern)) {
    if (!/<EntityPicker\b/.test(block[0])) continue;

    const openTagMatch = block[0].match(/^<FormField\b[^>]*>/);
    if (openTagMatch) {
      for (const label of extractAttributeValues(openTagMatch[0], 'label')) {
        const match = label.match(RAW_PICKER_PROMPT_PATTERN);
        if (match) issues.push(`FormField label "${label}" contains raw identifier prompt "${match[0]}"`);
      }
    }

    for (const pickerMatch of block[0].matchAll(/<EntityPicker\b[\s\S]*?\/>/g)) {
      for (const emptyLabel of extractAttributeValues(pickerMatch[0], 'emptyLabel')) {
        const match = emptyLabel.match(RAW_PICKER_PROMPT_PATTERN);
        if (match) issues.push(`EntityPicker emptyLabel "${emptyLabel}" contains raw identifier prompt "${match[0]}"`);
      }
    }
  }

  return issues;
}
