import { flushSync } from 'svelte';
import { expect, it, vi } from 'vitest';
import { accessibleName, labelContentNameMismatches, visibleLabel } from '#test/a11y.js';
import { findControl, mountWithState, setFieldValue } from '#test/mount.js';
import CodeRewritingFields from './CodeRewritingFields.svelte';

it('associates visible labels with alias and pool controls and names fallback remove buttons', () => {
  const onchange = vi.fn();
  const { target } = mountWithState(CodeRewritingFields, {
    modelRewriting: true,
    aliases: [{ id: 'alias-1', alias: 'team-code', target: 'gpt-5' }],
    modelPools: [{ id: 'pool-1', publicModel: 'gpt-5', targets: ['gpt-5', 'gpt-5-mini', 'gpt-4.1'] }],
    recoveryAttempts: 1,
    models: ['gpt-5', 'gpt-5-mini', 'gpt-4.1'],
    onchange
  });

  const aliasName = findControl(target, 'Alias name', HTMLInputElement);
  const targetModel = findControl(target, 'Target native model', HTMLSelectElement);
  const publicModel = findControl(target, 'Public model', HTMLSelectElement);
  const fallback1 = findControl(target, 'Fallback 1 model', HTMLSelectElement);
  const fallback2 = findControl(target, 'Fallback 2 model', HTMLSelectElement);

  for (const control of [aliasName, targetModel, publicModel, fallback1, fallback2]) {
    expect(control.id).not.toBe('');
    expect(control.hasAttribute('aria-label')).toBe(false);
    expect(control.closest('.form-field')?.classList.contains('compact')).toBe(true);
  }

  const removeFallback1 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove fallback 1 model"]');
  const removeFallback2 = target.querySelector<HTMLButtonElement>('button[aria-label="Remove fallback 2 model"]');
  expect(removeFallback1).not.toBeNull();
  expect(removeFallback2).not.toBeNull();
  expect(removeFallback2?.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');

  setFieldValue(aliasName, 'team-fast');
  expect(onchange).toHaveBeenCalled();

  removeFallback2?.click();
  flushSync();
  expect(target.querySelector('button[aria-label="Remove fallback 2 model"]')).toBeNull();
});

it('gives alias and model recovery pool Remove buttons unique accessible names with 1-based fallback indices', () => {
  const { target } = mountWithState(CodeRewritingFields, {
    modelRewriting: true,
    aliases: [
      { id: 'alias-1', alias: 'team-code', target: 'gpt-5' },
      { id: 'alias-2', alias: '', target: 'gpt-5-mini' }
    ],
    modelPools: [
      { id: 'pool-1', publicModel: 'gpt-5', targets: ['gpt-5', 'gpt-5-mini'] },
      { id: 'pool-2', publicModel: '', targets: ['gpt-4.1'] }
    ],
    recoveryAttempts: 1,
    models: ['gpt-5', 'gpt-5-mini', 'gpt-4.1']
  });

  const removeButtons = [...target.querySelectorAll('button')].filter((el) => visibleLabel(el) === 'Remove');
  expect(removeButtons.map(accessibleName)).toEqual([
    'Remove alias team-code',
    'Remove alias 2',
    'Remove recovery pool gpt-5',
    'Remove recovery pool 2'
  ]);
  expect(labelContentNameMismatches(target)).toEqual([]);
});

it('hands off focus when removing aliases, pools, fallbacks, and clearing mappings', async () => {
  const props = $state({
    modelRewriting: true,
    aliases: [
      { id: 'alias-1', alias: 'fast', target: 'gpt-5' },
      { id: 'alias-2', alias: 'deep', target: 'gpt-4.1' }
    ],
    modelPools: [{ id: 'pool-1', publicModel: 'gpt-5', targets: ['gpt-5', 'gpt-5-mini', 'gpt-4.1'] }],
    recoveryAttempts: 1,
    models: ['gpt-5', 'gpt-5-mini', 'gpt-4.1']
  });
  const { target } = mountWithState(CodeRewritingFields, props, { attach: true });

  // Remove first alias -> focuses second alias remove button
  const aliasRemoves = () => target.querySelectorAll<HTMLButtonElement>('[data-remove-alias]');
  aliasRemoves()[0]!.focus();
  aliasRemoves()[0]!.click();
  flushSync();
  await Promise.resolve();
  expect(document.activeElement).toBe(aliasRemoves()[0]);

  // Remove last alias -> focuses Add alias button
  aliasRemoves()[0]!.focus();
  aliasRemoves()[0]!.click();
  flushSync();
  await Promise.resolve();
  expect(document.activeElement).toBe(target.querySelector('[data-add-alias]'));

  // Remove fallback 2 -> no remove-fallback buttons left -> focuses + Add fallback model
  const removeFallback = target.querySelector<HTMLButtonElement>('[data-remove-fallback]')!;
  removeFallback.focus();
  removeFallback.click();
  flushSync();
  await Promise.resolve();
  expect(document.activeElement).toBe(target.querySelector('[data-add-fallback]'));

  // Disable rewriting with a pool present -> click Clear mappings -> focuses checkbox
  props.modelRewriting = false;
  flushSync();
  const clearBtn = [...target.querySelectorAll<HTMLButtonElement>('button')].find(
    (btn) => btn.textContent?.trim() === 'Clear mappings'
  )!;
  clearBtn.focus();
  clearBtn.click();
  flushSync();
  await Promise.resolve();
  expect(document.activeElement).toBe(target.querySelector('#code-model-rewriting'));
});
