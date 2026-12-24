import { ESLint } from 'eslint';
import { describe, expect, it } from 'vitest';

const eslint = new ESLint({ cwd: process.cwd() });

async function ruleIds(source: string, filePath: string): Promise<string[]> {
  const [result] = await eslint.lintText(source, { filePath });
  return result.messages.map((message) => message.ruleId).filter((id): id is string => Boolean(id));
}

describe('CRUD primitive ESLint guardrails', () => {
  it('rejects raw tables, badges, text-buttons, textareas, and selects in feature components', async () => {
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
    expect(await ruleIds('<p class="field-error">Required</p>', filePath)).toContain('primitives/no-raw-field-error');
    expect(await ruleIds('<small class="field-error">Required</small>', filePath)).toContain(
      'primitives/no-raw-field-error'
    );
    expect(await ruleIds('<p class:field-error={true}>Required</p>', filePath)).toContain(
      'primitives/no-raw-field-error'
    );
  });

  it('allows raw HTML primitives inside shared components', async () => {
    const filePath = 'src/lib/components/Sample.svelte';
    const source = `
      <table class="data-table"><tbody><tr><td>x</td></tr></tbody></table>
      <span class="badge">Active</span>
      <button type="button" class="text-button">Edit</button>
      <textarea rows="3"></textarea>
      <select><option value="a">A</option></select>
      <p class="field-error">Required</p>
      <small class="field-error">Required</small>
    `;
    const ids = await ruleIds(source, filePath);
    expect(ids.filter((id) => id.startsWith('primitives/'))).toEqual([]);
  });
});
