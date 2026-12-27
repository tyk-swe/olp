import { readdirSync, readFileSync } from 'node:fs';
import { join, relative } from 'node:path';
import { fileURLToPath } from 'node:url';
import { ESLint } from 'eslint';
import { describe, expect, it } from 'vitest';

const eslint = new ESLint({ cwd: process.cwd() });
const srcRoot = fileURLToPath(new URL('../..', import.meta.url));
const tokensPath = fileURLToPath(new URL('../../styles/tokens.css', import.meta.url));

// Runtime-injected or parent-scoped custom properties that are intentionally
// not declared in tokens.css.
const runtimeOrScopedCustomProperties = new Set([
  '--brand-fill',
  '--brand-fill-hover',
  '--brand-foreground',
  '--brand-on-dark',
  '--indicator-x',
  '--indicator-w',
  '--sidebar-identity-inset'
]);

function collectStyleSources(dir: string): string[] {
  const results: string[] = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const fullPath = join(dir, entry.name);
    if (entry.isDirectory()) {
      results.push(...collectStyleSources(fullPath));
    } else if (entry.name.endsWith('.css') || entry.name.endsWith('.svelte')) {
      results.push(fullPath);
    }
  }
  return results;
}

async function ruleIds(source: string, filePath: string): Promise<string[]> {
  const [result] = await eslint.lintText(source, { filePath });
  return result.messages.map((message) => message.ruleId).filter((id): id is string => Boolean(id));
}

describe('CRUD primitive ESLint guardrails', () => {
  it('rejects raw tables, badges, text-buttons, textareas, selects, and switches in feature components', async () => {
    const filePath = 'src/lib/features/example/Sample.svelte';

    expect(await ruleIds('<table class="data-table"><tbody><tr><td>x</td></tr></tbody></table>', filePath)).toContain(
      'primitives/no-raw-table'
    );
    expect(await ruleIds('<span class="badge ok">Active</span>', filePath)).toContain('primitives/no-raw-badge');
    expect(
      await ruleIds('<script>let tone = "ok";</script><span class={`badge ${tone}`}>Active</span>', filePath)
    ).toContain('primitives/no-raw-badge');
    expect(await ruleIds('<button type="button" class="text-button">Edit</button>', filePath)).toContain(
      'primitives/no-raw-text-button'
    );
    expect(await ruleIds('<button type="button" class:text-button={true}>Edit</button>', filePath)).toContain(
      'primitives/no-raw-text-button'
    );
    expect(await ruleIds('<textarea rows="3"></textarea>', filePath)).toContain('primitives/no-raw-textarea');
    expect(await ruleIds('<select><option value="a">A</option></select>', filePath)).toContain(
      'primitives/no-raw-select'
    );
    expect(await ruleIds('<button type="button" role="switch" aria-checked="false"></button>', filePath)).toContain(
      'primitives/no-raw-switch'
    );
    expect(await ruleIds('<p class="field-error">Required</p>', filePath)).toContain('primitives/no-raw-field-error');
    expect(await ruleIds('<small class="field-error">Required</small>', filePath)).toContain(
      'primitives/no-raw-field-error'
    );
    expect(await ruleIds('<p class:field-error={true}>Required</p>', filePath)).toContain(
      'primitives/no-raw-field-error'
    );
    expect(await ruleIds('<p class="inline-problem" role="alert">Failed</p>', filePath)).toContain(
      'primitives/no-raw-inline-problem'
    );
    expect(await ruleIds('<div class="inline-problem full" role="alert">Failed</div>', filePath)).toContain(
      'primitives/no-raw-inline-problem'
    );
    expect(await ruleIds('<p class:inline-problem={true} role="alert">Failed</p>', filePath)).toContain(
      'primitives/no-raw-inline-problem'
    );
    expect(await ruleIds('<span title="Full identifier">Short</span>', filePath)).toContain(
      'console-ux/no-noninteractive-title'
    );
    expect(await ruleIds('<code title={digest}>{short}</code>', filePath)).toContain(
      'console-ux/no-noninteractive-title'
    );
    expect(
      await ruleIds(
        '<FormField label="Name">{#snippet control(attrs)}<input {...attrs} />{/snippet}</FormField>',
        filePath
      )
    ).toContain('primitives/no-raw-input');
    expect(
      await ruleIds(
        '<FormField label="Password">{#snippet control(attrs)}<input {...attrs} type="password" />{/snippet}</FormField>',
        filePath
      )
    ).toContain('primitives/no-raw-input');
    expect(await ruleIds('<label class="form-field">Route<input type="text" /></label>', filePath)).toContain(
      'primitives/no-raw-input'
    );
    expect(await ruleIds('<input type="search" aria-label="Search" />', filePath)).toContain('primitives/no-raw-input');
  });

  it('allows non-text and composite raw inputs in feature components', async () => {
    const filePath = 'src/lib/features/example/Sample.svelte';
    const source = `
      <FormField label="Module">{#snippet control(attrs)}<input {...attrs} type="file" />{/snippet}</FormField>
      <FormField label="Tags">{#snippet control(attrs)}<div class="entry"><input {...attrs} type="text" /></div>{/snippet}</FormField>
      <label class="form-field"><input type="checkbox" /> Enable</label>
      <input type="radio" name="choice" value="a" />
      <input type="hidden" value="1" />
      <input type="color" aria-label="Accent" />
      <input type="range" aria-label="Volume" />
    `;
    const ids = await ruleIds(source, filePath);
    expect(ids).not.toContain('primitives/no-raw-input');
  });

  it('rejects raw tables, badges, text-buttons, textareas, selects, switches, and field errors in domain components', async () => {
    const filePath = 'src/lib/domain/example/Sample.svelte';

    expect(await ruleIds('<table class="data-table"><tbody><tr><td>x</td></tr></tbody></table>', filePath)).toContain(
      'primitives/no-raw-table'
    );
    expect(await ruleIds('<span class="badge ok">Active</span>', filePath)).toContain('primitives/no-raw-badge');
    expect(await ruleIds('<button type="button" class="text-button">Edit</button>', filePath)).toContain(
      'primitives/no-raw-text-button'
    );
    expect(await ruleIds('<textarea rows="3"></textarea>', filePath)).toContain('primitives/no-raw-textarea');
    expect(await ruleIds('<select><option value="a">A</option></select>', filePath)).toContain(
      'primitives/no-raw-select'
    );
    expect(await ruleIds('<button type="button" role="switch" aria-checked="false"></button>', filePath)).toContain(
      'primitives/no-raw-switch'
    );
    expect(await ruleIds('<span class="field-error">Required</span>', filePath)).toContain(
      'primitives/no-raw-field-error'
    );
    expect(await ruleIds('<p class="inline-problem" role="alert">Failed</p>', filePath)).toContain(
      'primitives/no-raw-inline-problem'
    );
    expect(await ruleIds('<p title={description}>{description}</p>', filePath)).toContain(
      'console-ux/no-noninteractive-title'
    );
    expect(
      await ruleIds(
        '<FormField label="Endpoint">{#snippet control(attrs)}<input {...attrs} type="url" />{/snippet}</FormField>',
        filePath
      )
    ).toContain('primitives/no-raw-input');
    expect(await ruleIds('<input type="search" aria-label="Filter" />', filePath)).toContain('primitives/no-raw-input');
  });

  it('allows raw HTML primitives inside shared components', async () => {
    const filePath = 'src/lib/components/Sample.svelte';
    const source = `
      <table class="data-table"><tbody><tr><td>x</td></tr></tbody></table>
      <span class="badge">Active</span>
      <button type="button" class="text-button">Edit</button>
      <textarea rows="3"></textarea>
      <select><option value="a">A</option></select>
      <button type="button" role="switch" aria-checked="false"></button>
      <p class="field-error">Required</p>
      <small class="field-error">Required</small>
      <FormField label="Name">{#snippet control(attrs)}<input {...attrs} type="text" />{/snippet}</FormField>
      <input type="search" aria-label="Search" />
      <p class="inline-problem" role="alert">Failed</p>
    `;
    const ids = await ruleIds(source, filePath);
    expect(ids.filter((id) => id.startsWith('primitives/'))).toEqual([]);
  });
});

describe('design token guardrails', () => {
  it('verifies every var(--...) reference resolves to a token declared in tokens.css', () => {
    const tokensCss = readFileSync(tokensPath, 'utf8');
    const declaredTokens = new Set([...tokensCss.matchAll(/(--[a-zA-Z0-9-]+)\s*:/g)].map((match) => match[1]));

    const undeclared: string[] = [];
    for (const filePath of collectStyleSources(srcRoot)) {
      const content = readFileSync(filePath, 'utf8');
      const localDeclarations = new Set([...content.matchAll(/(--[a-zA-Z0-9-]+)\s*:/g)].map((match) => match[1]));
      for (const match of content.matchAll(/var\(\s*(--[a-zA-Z0-9-]+)/g)) {
        const token = match[1];
        if (
          !declaredTokens.has(token) &&
          !localDeclarations.has(token) &&
          !runtimeOrScopedCustomProperties.has(token)
        ) {
          undeclared.push(`${relative(srcRoot, filePath)}: ${token}`);
        }
      }
    }

    expect(undeclared).toEqual([]);
  });
});
