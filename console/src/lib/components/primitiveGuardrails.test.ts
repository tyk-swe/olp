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
  });

  it('rejects raw Dialog with form or guard props or <form> descendants in feature components', async () => {
    const filePath = 'src/lib/features/example/Sample.svelte';

    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte"; let dirty = false;</script><Dialog title="Edit" {dirty}><p>Body</p></Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte";</script><Dialog title="Edit" dirty={true}><p>Body</p></Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte"; let busy = false;</script><Dialog title="Edit" {busy}><p>Body</p></Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte";</script><Dialog title="Edit" dismissOnBackdrop={false}><p>Body</p></Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte";</script><Dialog title="Edit"><form><input /></form></Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
    expect(
      await ruleIds(
        '<script>import Dialog from "#lib/components/Dialog.svelte";</script><Dialog title="Edit">{#snippet children(close)}<form><button type="button" onclick={close}>Cancel</button></form>{/snippet}</Dialog>',
        filePath
      )
    ).toContain('primitives/no-raw-form-dialog');
  });

  it('allows read-only raw Dialog and FormDialog in feature components', async () => {
    const filePath = 'src/lib/features/example/Sample.svelte';

    const readOnlyIds = await ruleIds(
      '<script>import Dialog from "#lib/components/Dialog.svelte";</script><Dialog title="Details" placement="side"><p>Read only</p></Dialog>',
      filePath
    );
    expect(readOnlyIds.filter((id) => id === 'primitives/no-raw-form-dialog')).toEqual([]);

    const formDialogIds = await ruleIds(
      '<script>import FormDialog from "#lib/components/FormDialog.svelte";</script><FormDialog title="Edit" dirty={false} busy={false}><form><input /></form></FormDialog>',
      filePath
    );
    expect(formDialogIds.filter((id) => id === 'primitives/no-raw-form-dialog')).toEqual([]);
  });

  it('allows raw HTML primitives inside shared components', async () => {
    const filePath = 'src/lib/components/Sample.svelte';
    const source = `
      <script>import Dialog from '#lib/components/Dialog.svelte';</script>
      <table class="data-table"><tbody><tr><td>x</td></tr></tbody></table>
      <span class="badge">Active</span>
      <button type="button" class="text-button">Edit</button>
      <textarea rows="3"></textarea>
      <select><option value="a">A</option></select>
      <button type="button" role="switch" aria-checked="false"></button>
      <p class="field-error">Required</p>
      <small class="field-error">Required</small>
      <Dialog title="Shared" dirty={true} busy={false}><form></form></Dialog>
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
